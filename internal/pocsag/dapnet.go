// Portions of this file are a Go port of, or are derived from, DAPNETGateway
// (https://github.com/g4klx/DAPNETGateway):
//   DAPNETNetwork.cpp, DAPNETGateway.cpp, POCSAGMessage.cpp
//
// Copyright (C) 2018,2020,2023-2025 Jonathan Naylor G4KLX
//
// The original is licensed under the GNU General Public License, version 2 or later.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

package pocsag

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
)

// How the client introduces itself. The DAPNET core knows this name and version.
const loginName = "MonsDVM v1.0"

const (
	maxLine = 1024
	maxText = 190 // what fits into upstream's packet to MMDVMHost

	dialTimeout  = 15 * time.Second
	writeTimeout = 10 * time.Second
)

// Variables, so that the tests need not wait.
var (
	recoverMin   = time.Second
	recoverMax   = time.Minute
	loginBackoff = []time.Duration{4 * time.Second, 8 * time.Second, 10 * time.Second, 20 * time.Second,
		time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 10 * time.Minute}
)

var errLogin = errors.New("login failed")

type message struct {
	kind     int
	ric      uint32
	function uint8
	text     string
	queued   time.Time
}

// isTime reports a message with the time of day, which is wrong when it is late.
func (m *message) isTime() bool {
	return m.kind == 5 && m.function == funcNumeric ||
		m.kind == 6 && m.function == funcAlphanumeric && strings.HasPrefix(m.text, "XTIME=")
}

// codewords estimates the length on the air exactly as upstream does.
func (m *message) codewords() int {
	n := 0
	switch m.function {
	case funcNumeric:
		n = len(m.text) / 5
	case funcAlphanumeric, funcAlert2:
		n = len(m.text) * 7 / 20
	}
	n++ // the address word
	n += n % 2
	return n + n%16 // a very long message includes sync words
}

// run keeps the connection to the DAPNET core until ctx ends.
func (h *Handler) run(ctx context.Context) {
	delay, failures := recoverMin, 0
	for ctx.Err() == nil {
		loggedIn, err := h.session(ctx)
		if ctx.Err() != nil {
			break
		}
		if loggedIn {
			delay, failures = recoverMin, 0
		}
		wait := delay
		if errors.Is(err, errLogin) {
			wait = loginBackoff[min(failures, len(loginBackoff)-1)]
			failures++
		} else {
			h.setStatus(false, "No connection to DAPNET: "+err.Error())
			delay = min(delay*2, recoverMax)
		}
		h.d.Logf("WARN", "[POCSAG] DAPNET: %v, next attempt in %v", err, wait)
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}
	h.setStatus(false, "Stopped")
}

// session runs one connection until it ends, which is always an error.
func (h *Handler) session(ctx context.Context) (loggedIn bool, err error) {
	dialer := net.Dialer{Timeout: dialTimeout}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(h.server, strconv.Itoa(h.port)))
	if err != nil {
		return false, err
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { conn.Close() })()

	send := func(s string) error {
		conn.SetWriteDeadline(time.Now().Add(writeTimeout))
		_, err := conn.Write([]byte(s))
		return err
	}
	h.d.Logf("INFO", "[POCSAG] Logging into DAPNET at %s", h.server)
	h.setStatus(false, "Logging into DAPNET")
	if err := send(fmt.Sprintf("[%s %s %s]\r\n", loginName, h.callsign, h.authKey)); err != nil {
		return false, err
	}

	r := bufio.NewReaderSize(conn, maxLine)
	for {
		raw, err := r.ReadSlice('\n')
		if err != nil {
			return loggedIn, err
		}
		line := strings.TrimRight(string(raw), "\r\n")
		if line == "" {
			continue
		}
		reply := "+\r\n"
		switch line[0] {
		case '+':
			continue
		case '-':
			h.d.Logf("WARN", "[POCSAG] DAPNET reports an error")
			continue
		case '2': // time synchronisation, the first one confirms the login
			if !loggedIn {
				loggedIn = true
				h.d.Logf("INFO", "[POCSAG] Logged into DAPNET")
				h.setStatus(true, "")
			}
			reply = line + ":0000\r\n+\r\n"
		case '3':
		case '4':
			h.setSchedule(line)
		case '7':
			reason := ""
			if len(line) > 2 {
				reason = strings.ReplaceAll(line[2:], h.authKey, "***")
				reason = ": " + printable(reason)
			}
			h.setStatus(false, "DAPNET refused the login"+reason)
			send(reply)
			return loggedIn, fmt.Errorf("%w%s", errLogin, reason)
		case '#':
			reply = h.receive(line)
		default:
			h.d.Logf("DEBUG", "[POCSAG] Unknown message from DAPNET: %q", strings.ReplaceAll(line, h.authKey, "***"))
			reply = "-\r\n"
		}
		if err := send(reply); err != nil {
			return loggedIn, err
		}
	}
}

// receive queues a message and returns the acknowledgement.
func (h *Handler) receive(line string) string {
	id, m := parseMessage(line)
	if m == nil {
		h.d.Logf("WARN", "[POCSAG] Malformed message from DAPNET: %q", line)
		return fmt.Sprintf("#%02X -\r\n", id)
	}
	h.enqueue(m)
	return fmt.Sprintf("#%02X +\r\n", id)
}

// parseMessage reads "#1A 6:1:94D:3:text", numbers in turn: message, type, speed,
// address (hexadecimal) and function. The returned id is the one to acknowledge
// with, m is nil if the message is malformed.
func parseMessage(line string) (id uint8, m *message) {
	number, rest, ok := strings.Cut(line[1:], " ")
	n, err := strconv.ParseUint(number, 16, 32)
	id = uint8(n + 1)
	if !ok || err != nil {
		return id, nil
	}
	f := strings.SplitN(rest, ":", 5)
	if len(f) < 4 {
		return id, nil
	}
	kind, err1 := strconv.ParseUint(f[0], 10, 8)
	ric, err2 := strconv.ParseUint(f[2], 16, 32)
	function, err3 := strconv.ParseUint(f[3], 10, 8)
	if err1 != nil || err2 != nil || err3 != nil || ric > maxRIC || function > funcAlphanumeric {
		return id, nil
	}
	text := ""
	if len(f) == 5 {
		text = f[4]
	}
	// Only a tone has no text. Upstream refuses that too, but then nobody could
	// send one.
	if len(text) > maxText || text == "" && function != funcAlert1 {
		return id, nil
	}
	return id, &message{kind: int(kind), ric: uint32(ric), function: uint8(function), text: text}
}

// parseSchedule reads "4:0123456789ABCDEF", the slots this transmitter may use.
func parseSchedule(line string) *[slots]bool {
	var s [slots]bool
	if len(line) > 2 {
		for i := range s {
			s[i] = strings.IndexByte(line[2:], "0123456789ABCDEF"[i]) >= 0
		}
	}
	return &s
}
