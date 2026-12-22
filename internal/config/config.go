// Package config reads config.yml (see config.example.yml) and the secrets in the environment.
package config

import (
	"fmt"
	"os"
	"strings"
	"time"
	_ "time/tzdata" // the image has no zoneinfo

	"go.yaml.in/yaml/v3"
)

type Config struct {
	Bridge struct {
		// Transport is how the serial line reaches us: "tcp" (default), a raw TCP <-> serial
		// bridge such as ESPHome's stream_server, or "esphome_api", ESPHome's serial_proxy over
		// its encrypted native API (key in ESPHOME_API_KEY).
		Transport string `yaml:"transport"`
		Host      string `yaml:"host"`
		Port      int    `yaml:"port"` // default 10001 for tcp, 6053 for esphome_api
		// SerialProxy is the serial_proxy's name on the device (esphome_api only); empty takes
		// the first.
		SerialProxy string `yaml:"serial_proxy"`
	} `yaml:"bridge"`
	MQTT struct {
		Host            string `yaml:"host"`
		Port            int    `yaml:"port"`
		Username        string `yaml:"username"`
		Topic           string `yaml:"topic"`
		DiscoveryPrefix string `yaml:"discovery_prefix"`
		ClientID        string `yaml:"client_id"`
		// TLS connects with TLS (port 8883 unless set), checking the broker's certificate against
		// the system's roots, or against CAFile when it's set.
		TLS    bool   `yaml:"tls"`
		CAFile string `yaml:"ca_file"`
	} `yaml:"mqtt"`
	PanelName string `yaml:"panel_name"`
	// DataDir keeps the event log archive and config snapshots (a volume in the container).
	// Empty turns both off: the logs are then read from the panel each time, as before.
	DataDir string `yaml:"data_dir"`
	// PanelTimeZone is the zone the panel keeps its clock in (with its own summer time setting),
	// for the clock's drift and for setting it. Default Europe/London.
	PanelTimeZone string             `yaml:"panel_time_zone"`
	Areas         []Area             `yaml:"areas"`
	Zones         map[int]ZoneConfig `yaml:"zones"`
	Gateway       Gateway            `yaml:"gateway"`
}

// Bridge transports.
const (
	TransportTCP        = "tcp"
	TransportESPHomeAPI = "esphome_api"
)

type Area struct {
	Number   int    `yaml:"number"`
	Name     string `yaml:"name"`
	EntityID string `yaml:"entity_id"`
}

type ZoneConfig struct {
	Name        string `yaml:"name"`
	DeviceClass string `yaml:"device_class"`
	EntityID    string `yaml:"entity_id"`
}

type Gateway struct {
	Host   string `yaml:"host"`
	Port   int    `yaml:"port"`
	Writes bool   `yaml:"writes"`
	// WritesUnverified also lets the app change settings whose address comes from Wintex's
	// tables but hasn't been checked on this model of panel (status "derived": every model but
	// the Elite 64). Off by default; turn it on to help check a model, with a backup taken first.
	WritesUnverified bool `yaml:"writes_unverified"`
	// Keypad lets texecom-dashboard press keys on the panel's virtual keypad (POST /v1/keypad).
	// Off by default: anything that can press keys can arm, disarm and open the engineer menu
	// with the right code.
	Keypad bool `yaml:"keypad"`
	// KeypadNames names the wired keypads, in keypad order, for the app's keypad picker
	// ("Hall"). The panel doesn't store names; unnamed ones are "Keypad 1" and so on.
	KeypadNames []string `yaml:"keypad_names"`
	// Reset lets texecom-dashboard reset an area after an alarm (POST /v1/areas/{n}/reset), as a
	// user would at the keypad. Only when the area is unset and the panel wants a reset.
	Reset bool `yaml:"reset"`
	// Clock lets texecom-dashboard set the panel's clock to the server's time (POST /v1/clock).
	Clock bool `yaml:"clock"`
	// Control lets texecom-dashboard set and unset areas (POST /v1/areas/{n}/arm and /disarm).
	// Unsetting needs a panel user's code, checked by the service. It also covers omitting and
	// reinstating zones (POST /v1/zones/{n}/omit and /reinstate), which need one too.
	Control bool `yaml:"control"`
	// Chime lets texecom-dashboard turn chime on and off (POST /v1/areas/{n}/chime), by pressing
	// the virtual keypad's Chime key, which needs no code.
	Chime bool `yaml:"chime"`
	// Tests lets texecom-dashboard run the panel's own tests (bell, strobe, speaker, panel and
	// digi outputs) with the panel's test command (POST /v1/tests/{test}/start). No code is asked
	// for. The bell test is loud and can be heard outside.
	Tests bool `yaml:"tests"`
	// TestsNotFitted are tests of sounders this house doesn't have ("bell", "strobe", "speaker"):
	// they aren't offered, and asking for one is refused.
	TestsNotFitted []string `yaml:"tests_not_fitted"`
	// Codes lets texecom-dashboard set or clear a panel user's code (POST /v1/users/{n}/code), with
	// the code of a panel user with Setup Users, as at the keypad, and lets a restore put back codes,
	// tags and the UDL password. It needs gateway.writes as well.
	Codes bool `yaml:"codes"`
	// Config addresses never read out, kept in a backup or put back, as [start, end) pairs: for
	// anyone who'd rather their codes or UDL password stayed in the service.
	Protected [][2]int `yaml:"protected"`
	// HomeAssistant, with its URL set, makes every request that changes anything (every one but a
	// GET) carry the signed-in Home Assistant user's own access token, which the service checks
	// with Home Assistant: only an admin (and one of Users, if set) gets through, and the write
	// journal and logs say who. The gateway token alone then can't change the panel. Unset, the
	// gateway token is enough, as before, and the service warns at startup.
	HomeAssistant GatewayHomeAssistant `yaml:"home_assistant"`
}

// Secrets come from the environment, never from config.yml.
type Secrets struct {
	UDLPassword   string // UDL_PASSWORD
	MQTTPassword  string // MQTT_PASSWORD
	AlarmCode     string // ALARM_CODE: disarming from HA needs it; unset, it's refused
	GatewayToken  string // GATEWAY_TOKEN: unset, the gateway API is off
	ESPHomeAPIKey string // ESPHOME_API_KEY: the bridge's api.encryption.key (esphome_api transport)
}

func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(data)
}

// GatewayHomeAssistant is where the gateway checks people's sign-ins.
type GatewayHomeAssistant struct {
	// URL is Home Assistant as this service reaches it, such as http://192.168.0.11 or
	// http://homeassistant.local:8123.
	URL string `yaml:"url"`
	// Users, if any, are the only Home Assistant users (by name or user ID) who may change the
	// panel through the gateway. Empty: every Home Assistant admin.
	Users []string `yaml:"users"`
}

func Parse(data []byte) (*Config, error) {
	var c Config
	if err := yaml.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	switch c.Bridge.Transport {
	case "":
		c.Bridge.Transport = TransportTCP
		fallthrough
	case TransportTCP:
		if c.Bridge.Port == 0 {
			return nil, fmt.Errorf("config: bridge.port is required")
		}
	case TransportESPHomeAPI:
		if c.Bridge.Port == 0 {
			c.Bridge.Port = 6053
		}
	default:
		return nil, fmt.Errorf("config: bridge.transport %q: want %s or %s", c.Bridge.Transport, TransportTCP, TransportESPHomeAPI)
	}
	if c.Bridge.Host == "" {
		return nil, fmt.Errorf("config: bridge.host is required")
	}
	if c.MQTT.Port == 0 {
		c.MQTT.Port = 1883
		if c.MQTT.TLS {
			c.MQTT.Port = 8883
		}
	}
	if c.MQTT.CAFile != "" && !c.MQTT.TLS {
		return nil, fmt.Errorf("config: mqtt.ca_file needs mqtt.tls: true")
	}
	if c.MQTT.Topic == "" {
		c.MQTT.Topic = "texecom"
	}
	if c.MQTT.DiscoveryPrefix == "" {
		c.MQTT.DiscoveryPrefix = "homeassistant"
	}
	if c.MQTT.ClientID == "" {
		c.MQTT.ClientID = "texecom-mqtt"
	}
	if c.PanelName == "" {
		c.PanelName = "Texecom alarm"
	}
	if c.PanelTimeZone == "" {
		c.PanelTimeZone = "Europe/London"
	}
	if _, err := time.LoadLocation(c.PanelTimeZone); err != nil {
		return nil, fmt.Errorf("config: panel_time_zone: %w", err)
	}
	if c.Gateway.Host == "" {
		c.Gateway.Host = "0.0.0.0"
	}
	if c.Gateway.Port == 0 {
		c.Gateway.Port = 8710
	}
	for _, t := range c.Gateway.TestsNotFitted {
		if t != "bell" && t != "strobe" && t != "speaker" {
			return nil, fmt.Errorf("config: gateway.tests_not_fitted %q: want bell, strobe or speaker", t)
		}
	}
	for _, r := range c.Gateway.Protected {
		if r[0] >= r[1] {
			return nil, fmt.Errorf("config: gateway.protected range %#x-%#x is empty", r[0], r[1])
		}
	}
	if u := c.Gateway.HomeAssistant.URL; u != "" && !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		return nil, fmt.Errorf("config: gateway.home_assistant.url %q: want http://… or https://…", u)
	}
	if len(c.Gateway.HomeAssistant.Users) > 0 && c.Gateway.HomeAssistant.URL == "" {
		return nil, fmt.Errorf("config: gateway.home_assistant.users needs gateway.home_assistant.url")
	}
	return &c, nil
}

func SecretsFromEnv() Secrets {
	return Secrets{
		UDLPassword:   os.Getenv("UDL_PASSWORD"),
		MQTTPassword:  os.Getenv("MQTT_PASSWORD"),
		AlarmCode:     os.Getenv("ALARM_CODE"),
		GatewayToken:  os.Getenv("GATEWAY_TOKEN"),
		ESPHomeAPIKey: os.Getenv("ESPHOME_API_KEY"),
	}
}
