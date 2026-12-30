package config

import "testing"

func TestParseMQTTAddress(t *testing.T) {
	for in, want := range map[string]string{
		"mqtts://MQTT.Example.org":       "mqtt.example.org:8883",
		"mqtt://192.0.2.1":               "192.0.2.1:1883",
		" mqtts://a.example:443 ":        "a.example:443",
		"mqtt://[2001:db8::1]":           "[2001:db8::1]:1883",
		"":                               "",
		"mqtt.example.org":               "",
		"mqtt.example.org:1883":          "",
		"https://example.org":            "",
		"mqtts://":                       "",
		"mqtts://:8883":                  "",
		"mqtts://user:pw@example.org":    "",
		"mqtts://example.org/path":       "",
		"mqtts://example.org/":           "",
		"mqtts://example.org?x=1":        "",
		"mqtts://example.org#x":          "",
		"mqtts://example.org:0":          "",
		"mqtts://example.org:70000":      "",
		"mqtts://example.org:8883:8883":  "",
		"mqtts://exa mple.org":           "",
		"mqtts://example.org\n:8883":     "",
		"unix:///var/run/docker.sock":    "",
		"mqtts://%65xample.org/../../..": "",
	} {
		got, tls, err := ParseMQTTAddress(in)
		if got != want || (err == nil) != (want != "") {
			t.Errorf("%q: got %q, %v; want %q", in, got, err, want)
		}
		if err == nil && tls != (in[:5] == "mqtts" || in[:6] == " mqtts") {
			t.Errorf("%q: tls=%v", in, tls)
		}
	}
}
