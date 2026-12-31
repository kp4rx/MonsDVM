// Package mqtttest has a small MQTT 3.1.1 server for tests, like httptest. It
// knows exact topics only. It is not part of the program.
//
// SPDX-License-Identifier: GPL-2.0-only
package mqtttest

import (
	"net"
	"sync"
	"testing"
	"time"

	"github.com/eclipse/paho.mqtt.golang/packets"
)

// Message is a message that a client published, or its will.
type Message struct {
	Topic    string
	Payload  string
	Retained bool
	ClientID string // "" for Publish
	Will     bool
}

// Login is what a client connected with.
type Login struct{ ClientID, Username, Password string }

// Broker is a running server.
type Broker struct {
	Addr string // "mqtt://127.0.0.1:port"

	ln       net.Listener
	mu       sync.Mutex
	refuse   bool
	refused  string // topic
	logins   []Login
	log      []Message
	retained map[string]Message
	clients  map[*client]bool
	changed  chan struct{} // closed at each change
}

type client struct {
	conn net.Conn
	mu   sync.Mutex // one writer at a time
	id   string
	subs map[string]bool
}

// New starts a broker that stops with the test.
func New(t testing.TB) *Broker {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	b := &Broker{Addr: "mqtt://" + ln.Addr().String(), ln: ln, retained: map[string]Message{},
		clients: map[*client]bool{}, changed: make(chan struct{})}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go b.serve(&client{conn: c, subs: map[string]bool{}})
		}
	}()
	t.Cleanup(func() { ln.Close(); b.Drop() })
	return b
}

// Drop cuts all connections.
func (b *Broker) Drop() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for c := range b.clients {
		c.conn.Close()
	}
}

// Refuse makes the broker refuse logins.
func (b *Broker) Refuse(on bool) { b.mu.Lock(); b.refuse = on; b.mu.Unlock() }

// RefuseTopic makes the broker refuse subscriptions to topic.
func (b *Broker) RefuseTopic(topic string) { b.mu.Lock(); b.refused = topic; b.mu.Unlock() }

// Retain sends a message and keeps it for later subscribers.
func (b *Broker) Retain(topic, payload string) {
	b.publish(Message{Topic: topic, Payload: payload, Retained: true})
}

// Logins returns all login attempts.
func (b *Broker) Logins() []Login {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]Login(nil), b.logins...)
}

// Messages returns everything published to topic so far; "" for all topics.
func (b *Broker) Messages(topic string) []Message {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []Message
	for _, m := range b.log {
		if topic == "" || m.Topic == topic {
			out = append(out, m)
		}
	}
	return out
}

// Clients returns the number of connections.
func (b *Broker) Clients() int { b.mu.Lock(); defer b.mu.Unlock(); return len(b.clients) }

// Wait waits up to ten seconds until ok returns true.
func (b *Broker) Wait(t testing.TB, what string, ok func() bool) {
	t.Helper()
	limit := time.After(10 * time.Second)
	for {
		b.mu.Lock()
		ch := b.changed
		b.mu.Unlock()
		if ok() {
			return
		}
		select {
		case <-ch:
		case <-time.After(20 * time.Millisecond):
		case <-limit:
			t.Fatalf("waited too long for: %s", what)
		}
	}
}

// Publish sends a message to the subscribers.
func (b *Broker) Publish(topic string, payload []byte) {
	b.publish(Message{Topic: topic, Payload: string(payload)})
}

func (b *Broker) publish(m Message) {
	b.mu.Lock()
	b.log = append(b.log, m)
	if m.Retained {
		b.retained[m.Topic] = m
	}
	var to []*client
	for c := range b.clients {
		if c.subs[m.Topic] {
			to = append(to, c)
		}
	}
	b.notify()
	b.mu.Unlock()
	for _, c := range to {
		c.deliver(m, false)
	}
}

func (b *Broker) notify() { close(b.changed); b.changed = make(chan struct{}) } // requires mu

func (c *client) deliver(m Message, retained bool) {
	p := packets.NewControlPacket(packets.Publish).(*packets.PublishPacket)
	p.TopicName, p.Payload, p.Retain, p.Qos, p.MessageID = m.Topic, []byte(m.Payload), retained, 1, 1
	c.write(p)
}

func (c *client) write(p packets.ControlPacket) {
	c.mu.Lock()
	defer c.mu.Unlock()
	_ = p.Write(c.conn)
}

func (b *Broker) serve(c *client) {
	defer c.conn.Close()
	p, err := packets.ReadPacket(c.conn)
	hello, ok := p.(*packets.ConnectPacket)
	if err != nil || !ok {
		return
	}
	c.id = hello.ClientIdentifier
	ack := packets.NewControlPacket(packets.Connack).(*packets.ConnackPacket)
	b.mu.Lock()
	b.logins = append(b.logins, Login{c.id, hello.Username, string(hello.Password)})
	if b.refuse {
		ack.ReturnCode = packets.ErrRefusedNotAuthorised
	} else {
		b.clients[c] = true
	}
	b.notify()
	b.mu.Unlock()
	c.write(ack)
	if ack.ReturnCode != 0 {
		return
	}
	clean := false
	defer func() {
		b.mu.Lock()
		delete(b.clients, c)
		b.notify()
		b.mu.Unlock()
		if hello.WillFlag && !clean {
			b.publish(Message{hello.WillTopic, string(hello.WillMessage), hello.WillRetain, c.id, true})
		}
	}()
	for {
		p, err := packets.ReadPacket(c.conn)
		if err != nil {
			return
		}
		switch p := p.(type) {
		case *packets.PublishPacket:
			b.publish(Message{p.TopicName, string(p.Payload), p.Retain, c.id, false})
			if p.Qos == 1 {
				a := packets.NewControlPacket(packets.Puback).(*packets.PubackPacket)
				a.MessageID = p.MessageID
				c.write(a)
			}
		case *packets.SubscribePacket:
			a := packets.NewControlPacket(packets.Suback).(*packets.SubackPacket)
			a.MessageID, a.ReturnCodes = p.MessageID, append([]byte(nil), p.Qoss...)
			var kept []Message
			b.mu.Lock()
			for i, t := range p.Topics {
				if b.refused == t {
					a.ReturnCodes[i] = 0x80
					continue
				}
				c.subs[t] = true
				if m, ok := b.retained[t]; ok {
					kept = append(kept, m)
				}
			}
			b.mu.Unlock()
			c.write(a)
			for _, m := range kept {
				c.deliver(m, true)
			}
		case *packets.PingreqPacket:
			c.write(packets.NewControlPacket(packets.Pingresp))
		case *packets.DisconnectPacket:
			clean = true
			return
		}
	}
}
