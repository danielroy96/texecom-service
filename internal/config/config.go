// Package config reads config.yml (see config.example.yml) and the secrets in the environment.
package config

import (
	"fmt"
	"os"

	"go.yaml.in/yaml/v3"
)

type Config struct {
	Bridge struct {
		Host string `yaml:"host"`
		Port int    `yaml:"port"`
	} `yaml:"bridge"`
	MQTT struct {
		Host            string `yaml:"host"`
		Port            int    `yaml:"port"`
		Username        string `yaml:"username"`
		Topic           string `yaml:"topic"`
		DiscoveryPrefix string `yaml:"discovery_prefix"`
		ClientID        string `yaml:"client_id"`
	} `yaml:"mqtt"`
	PanelName string             `yaml:"panel_name"`
	Areas     []Area             `yaml:"areas"`
	Zones     map[int]ZoneConfig `yaml:"zones"`
	Gateway   Gateway            `yaml:"gateway"`
}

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
	// Config addresses never read out or written, as [start, end) pairs: the UDL password and
	// user codes. The memory map's secret fields are protected as well.
	Protected [][2]int `yaml:"protected"`
}

// Secrets come from the environment, never from config.yml.
type Secrets struct {
	UDLPassword  string // UDL_PASSWORD
	MQTTPassword string // MQTT_PASSWORD
	AlarmCode    string // ALARM_CODE: disarming from HA needs it; unset, it's refused
	GatewayToken string // GATEWAY_TOKEN: unset, the gateway API is off
}

func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(data)
}

func Parse(data []byte) (*Config, error) {
	var c Config
	if err := yaml.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	if c.Bridge.Host == "" || c.Bridge.Port == 0 {
		return nil, fmt.Errorf("config: bridge.host and bridge.port are required")
	}
	if c.MQTT.Port == 0 {
		c.MQTT.Port = 1883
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
	if c.Gateway.Host == "" {
		c.Gateway.Host = "0.0.0.0"
	}
	if c.Gateway.Port == 0 {
		c.Gateway.Port = 8710
	}
	for _, r := range c.Gateway.Protected {
		if r[0] >= r[1] {
			return nil, fmt.Errorf("config: gateway.protected range %#x-%#x is empty", r[0], r[1])
		}
	}
	return &c, nil
}

func SecretsFromEnv() Secrets {
	return Secrets{
		UDLPassword:  os.Getenv("UDL_PASSWORD"),
		MQTTPassword: os.Getenv("MQTT_PASSWORD"),
		AlarmCode:    os.Getenv("ALARM_CODE"),
		GatewayToken: os.Getenv("GATEWAY_TOKEN"),
	}
}
