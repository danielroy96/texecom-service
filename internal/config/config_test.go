package config

import (
	"os"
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
	if c.Bridge.Port != 10001 || c.MQTT.Topic != "texecom" || c.Gateway.Port != 8710 || c.Gateway.Writes {
		t.Errorf("got %+v", c)
	}
	if len(c.Gateway.Protected) != 2 || c.Gateway.Protected[0] != [2]int{0x1668, 0x1680} {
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
