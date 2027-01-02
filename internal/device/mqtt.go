package device

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
	"github.com/eclipse/paho.mqtt.golang/packets"

	"monsdvm/internal/config"
	"monsdvm/internal/securelink"
)

const (
	connectTimeout = 30 * time.Second
	websocketPath  = "/mqtt" // docs/remote-protocol.md
)

// ClientOptions prepares a connection to a server. The caller reconnects.
func (i Identity) ClientOptions(srv config.MQTTServer, clientID string) (*mqtt.ClientOptions, error) {
	hostPort, scheme, err := config.ParseMQTTAddress(srv.Address())
	if err != nil {
		return nil, err
	}
	o := mqtt.NewClientOptions()
	o.SetClientID(clientID)
	if o.Username, o.Password = srv.Username, srv.Password; o.Username == "" {
		o.Username, o.Password = i.ID, i.Password(hostPort)
	}
	o.SetTLSConfig(&tls.Config{MinVersion: tls.VersionTLS12})
	switch scheme {
	case "wss":
		o.AddBroker("wss://" + hostPort + websocketPath)
	case "mqtts":
		o.AddBroker("ssl://" + hostPort)
	default:
		o.AddBroker("tcp://" + hostPort)
	}
	o.SetProtocolVersion(4) // 3.1.1, without a second attempt with 3.1
	o.SetAutoReconnect(false)
	o.SetCleanSession(true)
	o.SetKeepAlive(60 * time.Second)
	o.SetPingTimeout(20 * time.Second)
	o.SetConnectTimeout(connectTimeout)
	o.SetWriteTimeout(connectTimeout)
	return o, nil
}

// Connect connects c, or gives up when ctx ends.
func Connect(ctx context.Context, c mqtt.Client) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	err := Wait(ctx, c.Connect(), 2*connectTimeout)
	if err != nil {
		c.Disconnect(0)
	}
	switch {
	case errors.Is(err, packets.ErrorRefusedNotAuthorised), errors.Is(err, packets.ErrorRefusedBadUsernameOrPassword):
		return errors.New("the server refused this hotspot's login. This can happen after writing a new SD card. It works again by itself within 24 hours")
	case errors.Is(err, packets.ErrorRefusedIDRejected):
		return errors.New("the server refused this hotspot's ID")
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return errors.New("the server's name was not found")
	}
	return err
}

// Wait waits for t, for ctx or for the time limit.
func Wait(ctx context.Context, t mqtt.Token, limit time.Duration) error {
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case <-t.Done():
		return t.Error()
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return errors.New("the server did not answer")
	}
}

// SubscribeUpdates asks for the announcements of new versions and passes them to
// notice, which must not block. wait returns when the server has answered; one that
// does not know the topic refuses, and the caller goes on without.
func SubscribeUpdates(c mqtt.Client, notice func(payload []byte)) (wait func(context.Context) error) {
	t := c.Subscribe(securelink.UpdateTopic, 1, func(_ mqtt.Client, m mqtt.Message) { notice(m.Payload()) })
	return func(ctx context.Context) error {
		if err := Wait(ctx, t, connectTimeout); err != nil {
			return err
		}
		if t.(*mqtt.SubscribeToken).Result()[securelink.UpdateTopic] > 2 {
			return errors.New("the server refused the subscription")
		}
		return nil
	}
}
