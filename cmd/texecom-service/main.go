// texecom-service: a Texecom Premier Elite alarm panel to Home Assistant over MQTT, and the panel
// gateway API for texecom-dashboard. See the README.
package main

import (
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/danielroy96/texecom-service/internal/api"
	"github.com/danielroy96/texecom-service/internal/config"
	"github.com/danielroy96/texecom-service/internal/history"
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

	mq := mqttclient.New(cfg, sec.MQTTPassword)
	svc := panel.New(cfg, sec, mq, panel.DefaultTiming())
	mq.Start(svc)

	if sec.GatewayToken == "" {
		slog.Warn("GATEWAY_TOKEN not set: the gateway API is off")
	} else {
		mem := panelmem.New(svc, sec.UDLPassword, panelmem.DefaultTiming())
		srv := api.New(svc, mem, sec.GatewayToken, cfg.Gateway)
		srv.Location, _ = time.LoadLocation(cfg.PanelTimeZone) // checked by config.Parse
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
			go keeper.Run(ctx)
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

	svc.Run(ctx)
	mq.Stop(cfg.MQTT.Topic + "/status")
}
