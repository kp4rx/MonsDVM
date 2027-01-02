package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/device"
	"monsdvm/internal/model"
	"monsdvm/internal/mqtttest"
	"monsdvm/internal/securelink"
)

// fill puts a marker into every string, and a recognizable number into every
// number, of a configuration or status. New fields are covered by themselves.
func fill(v reflect.Value) {
	switch v.Kind() {
	case reflect.String:
		v.SetString("LEAK")
	case reflect.Int, reflect.Int32, reflect.Int64:
		v.SetInt(987654321)
	case reflect.Uint32, reflect.Uint64:
		v.SetUint(987654321)
	case reflect.Uint16:
		v.SetUint(54321)
	case reflect.Uint8:
		v.SetUint(231)
	case reflect.Float64:
		v.SetFloat(98.7654321)
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fill(v.Elem())
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 2, 2))
		for i := range v.Len() {
			fill(v.Index(i))
		}
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			return
		}
		for i := range v.NumField() {
			fill(v.Field(i))
		}
	}
}

// Nothing personal except the callsign.
func TestNothingPersonalIsSent(t *testing.T) {
	var cfg config.Config
	var modem model.ModemStatus
	var nets []model.NetworkStatus
	fill(reflect.ValueOf(&cfg).Elem())
	fill(reflect.ValueOf(&modem).Elem())
	fill(reflect.ValueOf(&nets).Elem())
	if cfg.Networks[1].TGRewrites[1].FromID == 0 || cfg.General.Callsign != "LEAK" || cfg.Profile.Name != "LEAK" {
		t.Fatal("the configuration was not filled")
	}
	cfg.General.Callsign = "N0CALL"
	modem.Firmware = "MMDVM_HS_Dual_Hat-v1.6.1 LEAK 14.7456MHz ADF7021 FW by LEAK GitID #LEAK"
	r := Collect(Input{ID: "00112233445566778899", Version: "1.0", Config: &cfg, Modem: modem, Networks: nets,
		Profiles: 2, Counters: &Counters{}})
	r.Host = Host{} // this computer's numbers could look like a leak
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"leak", "98765", "98.76", "54321", "231"} {
		if strings.Contains(strings.ToLower(string(b)), bad) {
			t.Errorf("%q leaked: %s", bad, b)
		}
	}
	if r.Callsign != "N0CALL" || r.Modem.Hardware != "other" || r.Modem.Firmware != "MMDVM_HS_Dual_Hat-v1.6.1" || len(r.Modes) != 7 ||
		!reflect.DeepEqual(r.Networks, []Network{{"other", true}, {"other", true}}) {
		t.Errorf("report: %s", b)
	}

	// Every key that is sent. A new one must be described in docs/telemetry.md.
	var keys []string
	var walk func(string, any)
	walk = func(p string, v any) {
		switch v := v.(type) {
		case map[string]any:
			for k, e := range v {
				walk(p+"."+k, e)
			}
		case []any:
			if len(v) > 0 {
				walk(p+"[]", v[0])
			}
		default:
			keys = append(keys, p)
		}
	}
	var any map[string]any
	json.Unmarshal(b, &any)
	walk("", any)
	if len(keys) != 29 {
		t.Errorf("%d fields are sent, expected 29: %v", len(keys), keys)
	}

	for typed, want := range map[string]string{" n0call ": "N0CALL", "EA/N0CALL": "EA/N0CALL", "my hotspot": "", "Jörg1": "", "": ""} {
		cfg.General.Callsign = typed
		if r := Collect(Input{Config: &cfg, Counters: &Counters{}}); r.Callsign != want {
			t.Errorf("callsign %q is sent as %q", typed, r.Callsign)
		}
	}
}

func TestSystemVersion(t *testing.T) {
	in := Input{Config: config.DefaultConfig(), Counters: &Counters{}}
	before := Collect(in).Host.OS
	in.System = "2027.2.0"
	if got := Collect(in).Host.OS; got != before+", system 2027.2.0" {
		t.Errorf("%q", got)
	}
}

func TestReportValues(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Modem.Hardware = "lshsdualhatgpio"
	cfg.Modes.YSF.Enable = true
	c := &Counters{}
	c.CallsNet.Add(3)
	r := Collect(Input{Config: cfg, Counters: c, Networks: []model.NetworkStatus{
		{Name: "x", Address: "3102.Master.BrandMeister.network", Enabled: true, Connected: true},
		{Name: "BrandMeister", Address: "brandmeister.network.example.org", Enabled: true},
		{Name: "BrandMeister", Address: "tgif.network", Enabled: true},
		{Address: "hotspot.uk.freedmr.link", Enabled: true},
		{Address: "digital.irn.radio", Enabled: true},
		{Address: "tgif.network", Enabled: false},
	}})
	want := []Network{{"brandmeister", true}, {"other", false}, {"tgif", false}, {"freedmr", false}, {"systemx", false}}
	if !reflect.DeepEqual(r.Networks, want) {
		t.Errorf("networks: %v", r.Networks)
	}
	if r.Modem.Hardware != "lshsdualhatgpio" || strings.Join(r.Modes, ",") != "dmr,ysf" || r.Counts.CallsNet != 3 {
		t.Errorf("report: %+v", r)
	}
}

func TestShortTexts(t *testing.T) {
	for in, want := range map[string]string{
		"": "", "MMDVM 20201108 (D-Star/DMR) W1AW": "MMDVM 20201108",
		"ZUMspot-v1.4.17 20190529 ADF7021 FW by CA6JAU": "ZUMspot-v1.4.17 20190529",
	} {
		if got := firmware(in); got != want {
			t.Errorf("firmware(%q) = %q, want %q", in, got, want)
		}
	}
	if got := parseOSRelease("NAME=\"Alpine Linux\"\nID=alpine\nVERSION_ID=3.25.1\n"); got != "Alpine Linux 3.25.1" {
		t.Errorf("os = %q", got)
	}
}

type fixture struct {
	*Sender
	mu    sync.Mutex
	cfg   config.TelemetryConfig
	asked int // for the identity: nothing may be written while off
	err   error
	heard []string // announcements
}

func (f *fixture) set(cfg config.TelemetryConfig) {
	f.mu.Lock()
	f.cfg = cfg
	f.mu.Unlock()
	f.Changed()
}

func start(t *testing.T, cfg config.TelemetryConfig) *fixture {
	f := &fixture{cfg: cfg}
	id := device.Identity{ID: "00112233445566778899", Secret: strings.Repeat("ab", 32)}
	f.Sender = &Sender{
		first: 20 * time.Millisecond, every: 50 * time.Millisecond,
		Settings: func() config.TelemetryConfig { f.mu.Lock(); defer f.mu.Unlock(); return f.cfg },
		Identity: func() (device.Identity, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.asked++
			return id, f.err
		},
		Report: func(id string) Report {
			return Collect(Input{ID: id, Config: config.DefaultConfig(), Counters: &Counters{}})
		},
		Notice: func(p []byte) { f.mu.Lock(); defer f.mu.Unlock(); f.heard = append(f.heard, string(p)) },
		Logf:   func(string, string, ...any) {},
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); f.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	return f
}

const topic = "monsdvm/v1/t/00112233445566778899/state"

func TestSendAndOptOut(t *testing.T) {
	b := mqtttest.New(t)
	on := config.TelemetryConfig{Enable: true, MQTTServer: config.MQTTServer{Server: b.Addr}}
	f := start(t, on)
	b.Wait(t, "two reports", func() bool { return len(b.Messages(topic)) >= 2 })
	m := b.Messages("")[0]
	var r Report
	if err := json.Unmarshal([]byte(m.Payload), &r); err != nil || r.V != 1 || r.ID != "00112233445566778899" || m.Retained {
		t.Errorf("message %+v: %v", m, err)
	}
	if l := b.Logins()[0]; l.ClientID != r.ID+"-t" || l.Username != r.ID || len(l.Password) != 64 {
		t.Errorf("login %+v", l)
	}
	f.set(config.TelemetryConfig{MQTTServer: on.MQTTServer})
	b.Wait(t, "off", func() bool { return f.Status().State == "off" && b.Clients() == 0 })
	n := len(b.Logins())
	time.Sleep(200 * time.Millisecond)
	if len(b.Logins()) != n {
		t.Error("connected after opting out")
	}
	if f.Status().LastSent.IsZero() {
		t.Error("time of the last report not kept")
	}
	f.set(on)
	b.Wait(t, "on again", func() bool { return len(b.Logins()) > n })
}

// The announced version comes with every report. If the server refuses to tell it
// or has none, the reports go on.
func TestAnnouncements(t *testing.T) {
	heard := func(f *fixture) int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.heard) }
	for _, how := range []string{"retained", "refused", "none"} {
		b := mqtttest.New(t)
		if how != "none" {
			b.Retain(securelink.UpdateTopic, "news")
		}
		if how == "refused" {
			b.RefuseTopic(securelink.UpdateTopic)
		}
		f := start(t, config.TelemetryConfig{Enable: true, MQTTServer: config.MQTTServer{Server: b.Addr}})
		b.Wait(t, how, func() bool { return len(b.Messages(topic)) >= 2 && (how != "retained" || heard(f) >= 2) })
		if n := heard(f); how != "retained" && n != 0 || f.Status().LastError != "" {
			t.Errorf("%s: %d announcements, %+v", how, n, f.Status())
		}
	}
}

func TestOffDoesNothing(t *testing.T) {
	b := mqtttest.New(t)
	f := start(t, config.TelemetryConfig{Enable: true}) // no server
	f.set(config.TelemetryConfig{MQTTServer: config.MQTTServer{Server: b.Addr}})
	time.Sleep(150 * time.Millisecond)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.asked != 0 || len(b.Logins()) != 0 || f.Status().State != "off" {
		t.Errorf("active while off: identity %d, logins %d", f.asked, len(b.Logins()))
	}
}

func TestRefusedLogin(t *testing.T) {
	b := mqtttest.New(t)
	b.Refuse(true)
	f := start(t, config.TelemetryConfig{Enable: true, MQTTServer: config.MQTTServer{Server: b.Addr, Username: "u", Password: "p"}})
	b.Wait(t, "error", func() bool { return f.Status().State == "error" })
	if e := f.Status().LastError; !strings.Contains(e, "refused") {
		t.Errorf("error %q", e)
	}
	if l := b.Logins()[0]; l.Username != "u" || l.Password != "p" {
		t.Errorf("own account not used: %+v", l)
	}
	time.Sleep(150 * time.Millisecond)
	if n := len(b.Logins()); n != 1 {
		t.Errorf("%d attempts without a pause", n)
	}
}

func TestIdentityError(t *testing.T) {
	f := start(t, config.TelemetryConfig{})
	f.mu.Lock()
	f.err = errors.New("card is broken")
	f.mu.Unlock()
	f.set(config.TelemetryConfig{Enable: true, MQTTServer: config.MQTTServer{Server: "mqtt://127.0.0.1:1"}})
	for range 200 {
		if f.Status().LastError == "card is broken" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("status %+v", f.Status())
}

func TestSpread(t *testing.T) {
	for range 1000 {
		if d := spread(interval); d < 4*time.Hour || d > 4*time.Hour+15*time.Minute {
			t.Fatalf("next report after %v", d)
		}
	}
}
