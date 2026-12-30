package config

import (
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"
)

var errMQTTAddress = errors.New(`the server must look like "wss://host", "mqtts://host:8883" or "mqtt://host:1883"`)

// ParseMQTTAddress checks a server address and returns its lowercase host:port,
// with the usual port if none is given, and its scheme: "mqtts" (TLS), "wss" (TLS
// and WebSocket, for servers behind a web proxy) or "mqtt" (not encrypted).
// A login or a path in the address is refused: it would be ignored.
func ParseMQTTAddress(s string) (hostPort, scheme string, err error) {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil {
		return "", "", errMQTTAddress // without err: it can quote a password
	}
	port := map[string]string{"mqtt": "1883", "mqtts": "8883", "wss": "443"}[u.Scheme]
	host := strings.ToLower(u.Hostname())
	if port == "" || host == "" || strings.ContainsAny(host, " \t%") ||
		strings.Contains(host, ":") && net.ParseIP(host) == nil || u.User != nil || u.Path != "" ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", "", errMQTTAddress
	}
	if u.Port() != "" {
		port = u.Port()
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return "", "", errMQTTAddress
	}
	return net.JoinHostPort(host, port), u.Scheme, nil
}
