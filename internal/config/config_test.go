package config

import (
	"os"
	"strings"
	"testing"
)

func TestExampleConfigParses(t *testing.T) {
	data, err := os.ReadFile("../../config.example.yml")
	if err != nil {
		t.Fatal(err)
	}
	c, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	if c.Bridge.Transport != TransportTCP || c.Bridge.Port != 10001 || c.MQTT.Topic != "texecom" || c.Gateway.Port != 8710 || c.Gateway.Writes {
		t.Errorf("got %+v", c)
	}
	if len(c.Gateway.Protected) != 0 { // a backup is complete unless someone chooses otherwise
		t.Errorf("protected ranges: %x", c.Gateway.Protected)
	}
	// Uncommented, the example's ranges are read as hex.
	c, err = Parse([]byte(strings.NewReplacer("  # protected:", "  protected:", "  #   - [0x", "    - [0x").Replace(string(data))))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Gateway.Protected) != 2 || c.Gateway.Protected[0] != [2]int{0x1668, 0x1678} {
		t.Errorf("protected ranges (hex in YAML): %x", c.Gateway.Protected)
	}
	if c.Zones[9].DeviceClass != "door" || c.Areas[0].EntityID != "alarm_control_panel.house_alarm" {
		t.Errorf("zones/areas: %+v %+v", c.Zones, c.Areas)
	}
}

func TestDefaultsAndErrors(t *testing.T) {
	c, err := Parse([]byte("bridge: {host: h, port: 1}\nmqtt: {host: m}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.MQTT.Port != 1883 || c.MQTT.DiscoveryPrefix != "homeassistant" || c.PanelName != "Texecom alarm" || c.Gateway.Host != "0.0.0.0" {
		t.Errorf("defaults: %+v", c)
	}
	for _, bad := range []string{"mqtt: {host: m}", "bridge: {host: h, port: 1}\ngateway: {protected: [[5, 5]]}", ": :"} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestBridgeTransports(t *testing.T) {
	c, err := Parse([]byte("bridge: {transport: esphome_api, host: h, serial_proxy: Texecom panel}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Bridge.Port != 6053 || c.Bridge.SerialProxy != "Texecom panel" {
		t.Errorf("esphome_api defaults: %+v", c.Bridge)
	}
	for _, bad := range []string{"bridge: {host: h}", "bridge: {transport: udp, host: h, port: 1}", "bridge: {transport: esphome_api}"} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestMQTTTLS(t *testing.T) {
	c, err := Parse([]byte("bridge: {host: h, port: 1}\nmqtt: {host: m, tls: true, ca_file: /config/ca.pem}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !c.MQTT.TLS || c.MQTT.Port != 8883 || c.MQTT.CAFile != "/config/ca.pem" {
		t.Errorf("TLS defaults: %+v", c.MQTT)
	}
	if _, err := Parse([]byte("bridge: {host: h, port: 1}\nmqtt: {host: m, ca_file: ca.pem}\n")); err == nil {
		t.Error("accepted ca_file without tls")
	}
}

func TestGatewayHomeAssistant(t *testing.T) {
	c, err := Parse([]byte("bridge: {host: h, port: 1}\ngateway: {home_assistant: {url: 'http://192.168.0.11', users: [Dan]}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Gateway.HomeAssistant.URL != "http://192.168.0.11" || len(c.Gateway.HomeAssistant.Users) != 1 {
		t.Errorf("got %+v", c.Gateway.HomeAssistant)
	}
	for _, bad := range []string{
		"bridge: {host: h, port: 1}\ngateway: {home_assistant: {url: '192.168.0.11'}}",
		"bridge: {host: h, port: 1}\ngateway: {home_assistant: {users: [Dan]}}",
	} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}
