// Package mqttclient connects the panel service to the MQTT broker (Eclipse Paho).
package mqttclient

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	paho "github.com/eclipse/paho.mqtt.golang"

	"github.com/danielroy96/texecom-service/internal/config"
)

// Handler is the side of the service that takes MQTT traffic.
type Handler interface {
	MQTTConnected()
	HandleMQTT(topic string, payload []byte)
}

type Client struct {
	c       paho.Client
	handler Handler
}

// New makes a client; Start connects it. The status topic's will marks the service offline.
func New(cfg *config.Config, password string) (*Client, error) {
	cl := &Client{}
	scheme := "tcp"
	var tlsCfg *tls.Config
	if cfg.MQTT.TLS {
		scheme = "ssl"
		tlsCfg = &tls.Config{MinVersion: tls.VersionTLS12, ServerName: cfg.MQTT.Host}
		if cfg.MQTT.CAFile != "" {
			pem, err := os.ReadFile(cfg.MQTT.CAFile)
			if err != nil {
				return nil, fmt.Errorf("mqtt.ca_file: %w", err)
			}
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(pem) {
				return nil, errors.New("mqtt.ca_file: no certificates in it")
			}
			tlsCfg.RootCAs = pool
		}
	}
	opts := paho.NewClientOptions().
		AddBroker(fmt.Sprintf("%s://%s:%d", scheme, cfg.MQTT.Host, cfg.MQTT.Port)).
		SetTLSConfig(tlsCfg).
		SetClientID(cfg.MQTT.ClientID).
		SetUsername(cfg.MQTT.Username).
		SetPassword(password).
		SetKeepAlive(60*time.Second).
		SetWill(cfg.MQTT.Topic+"/status", "offline", 1, true).
		SetAutoReconnect(true).
		SetConnectRetry(true).
		SetMaxReconnectInterval(time.Minute).
		SetOrderMatters(false).
		SetConnectionLostHandler(func(_ paho.Client, err error) { slog.Warn("MQTT connection lost", "err", err) }).
		SetOnConnectHandler(func(paho.Client) {
			if cl.handler != nil {
				cl.handler.MQTTConnected()
			}
		}).
		SetDefaultPublishHandler(func(_ paho.Client, m paho.Message) {
			if cl.handler != nil {
				cl.handler.HandleMQTT(m.Topic(), m.Payload())
			}
		})
	cl.c = paho.NewClient(opts)
	return cl, nil
}

func (cl *Client) Start(h Handler) {
	cl.handler = h
	cl.c.Connect() // retries in the background (SetConnectRetry)
}

func (cl *Client) Publish(topic string, payload []byte, retain bool) {
	cl.c.Publish(topic, 1, retain, payload)
}

func (cl *Client) Subscribe(topic string) {
	cl.c.Subscribe(topic, 1, nil) // messages go to the default handler
}

func (cl *Client) Unsubscribe(topic string) {
	cl.c.Unsubscribe(topic)
}

// Stop publishes offline and disconnects.
func (cl *Client) Stop(statusTopic string) {
	if t := cl.c.Publish(statusTopic, 1, true, "offline"); t.WaitTimeout(2 * time.Second) {
		_ = t.Error()
	}
	cl.c.Disconnect(500)
}
