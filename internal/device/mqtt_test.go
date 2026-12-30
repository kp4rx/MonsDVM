package device

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http/httptest"
	"strings"
	"testing"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"monsdvm/internal/config"
	"monsdvm/internal/mqtttest"
)

func TestServerURL(t *testing.T) {
	id, _ := newIdentity(nil)
	for in, want := range map[string]string{
		"wss://A.example":   "wss://a.example:443/mqtt",
		"mqtts://a.example": "ssl://a.example:8883",
		"mqtt://a.example":  "tcp://a.example:1883",
	} {
		o, err := id.ClientOptions(config.MQTTServer{Server: in}, "x")
		if err != nil || len(o.Servers) != 1 || o.Servers[0].String() != want || o.TLSConfig.InsecureSkipVerify {
			t.Errorf("%s: %v, %v", in, o.Servers, err)
		}
	}
}

// An mqtts:// server needs a certificate that is trusted and names the host.
func TestTLS(t *testing.T) {
	b := mqtttest.New(t)
	web := httptest.NewUnstartedServer(nil)
	web.StartTLS() // only for its certificate
	defer web.Close()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", web.TLS)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			in, err := ln.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", strings.TrimPrefix(b.Addr, "mqtt://"))
			if err != nil {
				in.Close()
				return
			}
			go func() { io.Copy(out, in); out.Close() }()
			go func() { io.Copy(in, out); in.Close() }()
		}
	}()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	id, _ := newIdentity(nil)
	roots := x509.NewCertPool()
	roots.AddCert(web.Certificate())
	try := func(host string, roots *x509.CertPool) error {
		o, err := id.ClientOptions(config.MQTTServer{Server: "mqtts://" + net.JoinHostPort(host, port)}, "x")
		if err != nil {
			t.Fatal(err)
		}
		o.TLSConfig.RootCAs = roots
		c := mqtt.NewClient(o)
		defer c.Disconnect(100)
		return Connect(context.Background(), c)
	}
	if err := try("127.0.0.1", nil); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Errorf("unknown certificate: %v", err)
	}
	if err := try("localhost", roots); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Errorf("certificate of another host: %v", err)
	}
	if len(b.Logins()) != 0 {
		t.Error("sent the login to a server that is not trusted")
	}
	if err := try("127.0.0.1", roots); err != nil {
		t.Errorf("good certificate: %v", err)
	}
	if l := b.Logins(); len(l) != 1 || l[0].Password != id.Password("127.0.0.1:"+port) {
		t.Errorf("logins %+v", l)
	}
}
