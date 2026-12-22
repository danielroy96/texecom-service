// texecom-service: a Texecom Premier Elite alarm panel to Home Assistant over MQTT, and the panel
// gateway API for texecom-dashboard. See the README.
package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/danielroy96/texecom-service/internal/api"
	"github.com/danielroy96/texecom-service/internal/codeguard"
	"github.com/danielroy96/texecom-service/internal/config"
	"github.com/danielroy96/texecom-service/internal/haauth"
	"github.com/danielroy96/texecom-service/internal/history"
	"github.com/danielroy96/texecom-service/internal/memmap"
	"github.com/danielroy96/texecom-service/internal/mqttclient"
	"github.com/danielroy96/texecom-service/internal/panel"
	"github.com/danielroy96/texecom-service/internal/panelmem"
)

func main() {
	level := slog.LevelInfo
	if os.Getenv("LOG_LEVEL") == "DEBUG" {
		level = slog.LevelDebug
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: level})))

	path := os.Getenv("CONFIG")
	if path == "" {
		path = "/config/config.yml"
	}
	cfg, err := config.Load(path)
	if err != nil {
		slog.Error("config", "err", err)
		os.Exit(1)
	}
	sec := config.SecretsFromEnv()
	for name, v := range map[string]string{"UDL_PASSWORD": sec.UDLPassword, "MQTT_PASSWORD": sec.MQTTPassword} {
		if v == "" {
			slog.Error(name + " is not set")
			os.Exit(1)
		}
	}
	if cfg.Bridge.Transport == config.TransportESPHomeAPI {
		if key, err := base64.StdEncoding.DecodeString(sec.ESPHomeAPIKey); err != nil || len(key) != 32 {
			slog.Error("ESPHOME_API_KEY must be the bridge's api.encryption.key (32 bytes, base64)")
			os.Exit(1)
		}
	}
	if sec.AlarmCode == "" {
		slog.Warn("ALARM_CODE not set: disarming from Home Assistant is disabled")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	if !cfg.MQTT.TLS {
		slog.Warn("MQTT without TLS (mqtt.tls): Home Assistant's disarm sends ALARM_CODE in plain text")
	}
	mq, err := mqttclient.New(cfg, sec.MQTTPassword)
	if err != nil {
		slog.Error("mqtt", "err", err)
		os.Exit(1)
	}
	svc := panel.New(cfg, sec, mq, panel.DefaultTiming())
	svc.Guard = codeguard.New(guardOptions("home_assistant", cfg.DataDir, svc))

	if sec.GatewayToken == "" {
		slog.Warn("GATEWAY_TOKEN not set: the gateway API is off")
	} else {
		if len(sec.GatewayToken) < MinTokenLength {
			slog.Warn(fmt.Sprintf("GATEWAY_TOKEN is short: use at least %d random characters (openssl rand -hex 32)", MinTokenLength))
		}
		if ip := net.ParseIP(cfg.Gateway.Host); ip == nil || !ip.IsLoopback() {
			slog.Warn("the gateway listens beyond this host, over plain HTTP: keep its port off the network (publish it only to 127.0.0.1, or a Docker network)",
				"host", cfg.Gateway.Host)
		}
		mem := panelmem.New(svc, sec.UDLPassword, panelmem.DefaultTiming())
		srv := api.New(svc, mem, sec.GatewayToken, cfg.Gateway)
		srv.Guard = codeguard.New(guardOptions("app", cfg.DataDir, svc))
		srv.UserGuards = codeguard.NewSet(guardOptions("app", cfg.DataDir, svc), func(id string) string {
			if cfg.DataDir == "" {
				return ""
			}
			return filepath.Join(cfg.DataDir, "codeguard-app-user-"+safeName(id)+".json")
		})
		srv.OnLockout = svc.CodeLockout
		if ha := cfg.Gateway.HomeAssistant; ha.URL != "" {
			users, err := haauth.New(haauth.Defaults(ha.URL, ha.Users))
			if err != nil {
				slog.Error("gateway.home_assistant", "err", err)
				os.Exit(1)
			}
			srv.Users = users
			slog.Info("gateway: changes need a Home Assistant admin's sign-in", "home_assistant", ha.URL, "users", ha.Users)
		} else {
			slog.Warn("gateway.home_assistant not set: the gateway token alone can change the panel. Set it so every change needs a Home Assistant admin's own sign-in")
		}
		srv.Location, _ = time.LoadLocation(cfg.PanelTimeZone) // checked by config.Parse
		if cfg.Gateway.Clock {
			svc.SetClock = func(ctx context.Context) error { _, err := srv.SetClock(ctx); return err }
		}
		srv.ZoneNames = map[int]string{}
		for z, zc := range cfg.Zones {
			srv.ZoneNames[z] = zc.Name
		}
		activity, err := history.OpenActivity(cfg.DataDir)
		if err != nil {
			slog.Error("data_dir", "err", err)
			os.Exit(1)
		}
		srv.Activity = activity
		defer activity.Save()
		go activity.Run(ctx, svc)
		if cfg.DataDir == "" {
			slog.Warn("data_dir not set: no event log archive or config snapshots")
		} else {
			keeper, err := history.Open(cfg.DataDir, svc, mem, cfg.Gateway.Protected, history.DefaultTiming())
			if err != nil {
				slog.Error("data_dir", "err", err)
				os.Exit(1)
			}
			defer keeper.Logs.Close()
			srv.History = keeper
			// Home Assistant's battery and supervision entities, for the zones with a wireless device.
			keeper.OnConfig = func(m *memmap.Map, config []byte) { svc.SetWirelessZones(m.WirelessZones(config)) }
			go keeper.Run(ctx)
			wireless, err := history.OpenWireless(cfg.DataDir)
			if err != nil {
				slog.Error("data_dir", "err", err)
				os.Exit(1)
			}
			defer wireless.Close()
			srv.Wireless = wireless
			go srv.RecordWireless(ctx, api.DefaultWirelessTiming())
			if cfg.Gateway.Tests {
				srv.StopLeftoverTests(ctx) // the panel's own tests never stop by themselves
			}
		}
		go mem.Heartbeat(ctx)
		go srv.WatchChanges(ctx)
		addr := net.JoinHostPort(cfg.Gateway.Host, strconv.Itoa(cfg.Gateway.Port))
		httpSrv := &http.Server{Addr: addr, Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
		go func() {
			slog.Info("gateway listening", "addr", addr, "writes", cfg.Gateway.Writes)
			if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				slog.Error("gateway", "err", err)
				stop()
			}
		}()
		defer func() {
			sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			httpSrv.Shutdown(sctx)
		}()
	}

	// After the gateway is set up: the first discovery includes the Set panel clock button.
	mq.Start(svc)
	svc.Run(ctx)
	mq.Stop(cfg.MQTT.Topic + "/status")
}

// MinTokenLength is the shortest GATEWAY_TOKEN that doesn't draw a warning.
const MinTokenLength = 32

// guardOptions is a code guard for one source of codes, kept in data_dir (when set) so a restart
// doesn't wipe the count, and reporting lockouts to Home Assistant and the app.
// safeName keeps a Home Assistant user ID to letters and digits, for a file name.
func safeName(id string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, id)
}

func guardOptions(name, dataDir string, svc *panel.Service) codeguard.Options {
	path := ""
	if dataDir != "" {
		path = filepath.Join(dataDir, "codeguard-"+name+".json")
	}
	o := codeguard.Defaults(name, path)
	o.OnLockout = svc.CodeLockout
	return o
}
