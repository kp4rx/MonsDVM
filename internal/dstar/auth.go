// Portions of this file are a Go port of, or are derived from, DStarGateway
// (https://github.com/F4FXL/DStarGateway):
//   Common/DPlusAuthenticator.cpp
//
// Copyright (C) 2012-2013,2015,2026 Jonathan Naylor G4KLX
// Copyright (C) 2021 Geoffrey Merck F4FXL / KC3FRA
//
// The original is licensed under the GNU General Public License, version 2 or later.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

package dstar

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"time"
)

const (
	authServer   = "auth.dstargateway.org:20001"
	authInterval = 6 * time.Hour
	authTimeout  = 10 * time.Second // for each step
	authMaxHosts = 5000
)

// authenticator logs in to the server that tells the REF reflectors which
// stations are registered. The server also returns the addresses of the
// reflectors, which are more reliable than a host list.
type authenticator struct {
	addr     string
	callsign string
	retry    time.Duration // after a failure, doubled up to 30 minutes
	logf     func(level, format string, args ...any)

	once  sync.Once
	tried chan struct{} // closed after the first attempt

	mu    sync.Mutex
	hosts map[string]string
	err   error
}

func newAuthenticator(callsign string, logf func(string, string, ...any)) *authenticator {
	return &authenticator{addr: authServer, callsign: callsign, retry: 30 * time.Second, logf: logf, tried: make(chan struct{})}
}

// run keeps the login fresh until ctx ends.
func (a *authenticator) run(ctx context.Context) {
	retry := a.retry
	for {
		hosts, err := a.login(ctx)
		if ctx.Err() != nil {
			return
		}
		a.mu.Lock()
		a.err = err
		if err == nil {
			a.hosts = hosts
		}
		a.mu.Unlock()
		a.once.Do(func() { close(a.tried) })

		wait := authInterval
		if err != nil {
			a.logf("WARN", "D-Star: login for REF reflectors failed: %v", err)
			wait = retry
			retry = min(2*retry, 30*time.Minute)
		} else {
			a.logf("INFO", "D-Star: logged in for REF reflectors, %d addresses", len(hosts))
			retry = a.retry
		}
		if !sleep(ctx, wait) {
			return
		}
	}
}

// host returns the address of a reflector, "" if the server did not name it.
func (a *authenticator) host(name string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.hosts[name]
}

func (a *authenticator) lastError() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.err
}

func (a *authenticator) login(ctx context.Context) (map[string]string, error) {
	d := net.Dialer{Timeout: authTimeout}
	conn, err := d.DialContext(ctx, "tcp", a.addr)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { conn.Close() })()

	conn.SetDeadline(time.Now().Add(authTimeout))
	if _, err := conn.Write(authRequest(a.callsign)); err != nil {
		return nil, err
	}

	// The server sends any number of packets and then closes the connection.
	hosts := make(map[string]string)
	buf := make([]byte, 4096)
	for packets := 0; packets < 1000; packets++ {
		conn.SetDeadline(time.Now().Add(authTimeout))
		if _, err := io.ReadFull(conn, buf[:2]); err != nil {
			if packets == 0 {
				return nil, fmt.Errorf("no answer: %w", err)
			}
			return hosts, nil
		}
		n := int(buf[1]&0x0F)<<8 | int(buf[0])
		if n < 3 {
			return nil, errors.New("invalid answer")
		}
		if _, err := io.ReadFull(conn, buf[2:n]); err != nil {
			return nil, fmt.Errorf("short answer: %w", err)
		}
		if buf[1]&0xC0 != 0xC0 || buf[2] != 0x01 {
			return nil, errors.New("invalid answer")
		}
		parseAuthHosts(buf[:n], hosts)
	}
	return hosts, nil
}

func authRequest(callsign string) []byte {
	b := make([]byte, 56)
	pad(b, "")
	copy(b, []byte{0x38, 0xC0, 0x01, 0x00})
	copy(b[4:12], callsign)
	copy(b[12:], "DV019999")
	copy(b[28:], "W7IB2")
	copy(b[40:], "DHS0257")
	return b
}

// parseAuthHosts reads records of 26 bytes: address, name, flags. The list also
// names repeaters and XRF reflectors; those are of no use here.
func parseAuthHosts(b []byte, hosts map[string]string) {
	for i := 8; i+25 < len(b); i += 26 {
		addr := strings.Trim(string(b[i:i+16]), " \x00")
		name := strings.Trim(string(b[i+16:i+24]), " \x00")
		active := b[i+25]&0x80 != 0
		if !active || !strings.HasPrefix(name, "REF") || net.ParseIP(addr) == nil || len(hosts) >= authMaxHosts {
			continue
		}
		hosts[name] = addr
	}
}

// sleep returns false if ctx ended first.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
