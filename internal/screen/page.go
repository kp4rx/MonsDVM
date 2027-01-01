package screen

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"monsdvm/internal/model"
)

// theme holds the colors of one of the web interface's themes
// (internal/web/static/app.css).
type theme struct {
	bg, card, surface, border, strong, text, muted, dim, accent, green, amber, red color
}

var (
	darkTheme = theme{
		bg: 0x0a0f16, card: 0x111824, surface: 0x172131, border: 0x253347,
		strong: 0x354965, text: 0xe6eef8, muted: 0x8ea1b8, dim: 0x66788f,
		accent: 0x22d3ee, green: 0x34d399, amber: 0xfbbf24, red: 0xf87171,
	}
	lightTheme = theme{
		bg: 0xf1f5f9, card: 0xffffff, surface: 0xf8fafc, border: 0xcbd5e1,
		strong: 0x94a3b8, text: 0x0f172a, muted: 0x475569, dim: 0x64748b,
		accent: 0x0284c7, green: 0x059669, amber: 0xd97706, red: 0xdc2626,
	}
)

// View is everything the screen shows.
type View struct {
	Status     model.FullStatus
	CPUPercent float64       // negative if unknown
	Notice     string        // shown instead of the system information
	Setup      *Setup        // instructions shown instead of everything else
	Light      bool          // light theme instead of dark
	SaverAfter time.Duration // idle time before the screensaver; 0 = never
}

// page draws the home page. Each part is redrawn only when its content
// changed, because filling a whole screen is slow on a Pi Zero.
type page struct {
	c                   *canvas
	regular, bold, mono *font
	t                   theme
	u                   float64 // size of one layout unit in pixels
	drawn               map[string]string
	started             [2]slotClock
	flags               map[flagKey]*flag

	idleSince time.Time
	idleMark  string
	saving    bool // the screensaver is showing
	saverAt   rect

	lastUntil time.Time // when the first of the last talkers disappears; zero if none is shown
}

type slotClock struct {
	call  string
	since time.Time
}

func newPage(w, h int) *page {
	u := math.Min(float64(w)/1000, float64(h)/720)
	return &page{
		c: newCanvas(w, h), u: math.Max(u, 0.75), drawn: map[string]string{}, flags: map[flagKey]*flag{},
		regular: mustFont(regularTTF), bold: mustFont(boldTTF), mono: mustFont(monoTTF),
	}
}

func (p *page) px(v float64) int { return int(math.Round(v * p.u)) }

// part redraws an area if key differs from what was last drawn there.
func (p *page) part(changed *[]rect, name, key string, r rect, draw func(rect)) {
	key = fmt.Sprint(r, key)
	if p.drawn[name] == key {
		return
	}
	p.drawn[name] = key
	p.c.fill(r, p.t.bg)
	draw(r)
	*changed = append(*changed, p.c.clip(r))
}

// draw updates the picture and returns the areas that changed.
func (p *page) draw(v View, now time.Time) []rect {
	st := v.Status
	p.lastUntil = time.Time{}
	p.t = darkTheme
	if v.Light {
		p.t = lightTheme
	}
	if v.Setup != nil {
		p.saving, p.idleSince = false, now
		return p.setup(v.Setup, v.Light)
	}
	if p.saverDue(v, now) {
		return p.saver(v, now)
	}
	p.saving = false
	var changed []rect

	var slots []int
	switch {
	case st.Modem.Duplex:
		slots = []int{0, 1}
	case st.Modem.Slot1 && !st.Modem.Slot2:
		slots = []int{0}
	default:
		slots = []int{1}
	}
	layout := fmt.Sprint(slots, v.Light)
	if p.drawn["layout"] != layout {
		p.drawn = map[string]string{"layout": layout}
		p.c.fill(rect{0, 0, p.c.w, p.c.h}, p.t.bg)
		changed = append(changed, rect{0, 0, p.c.w, p.c.h})
	}

	gap := p.px(10)
	head := rect{0, 0, p.c.w, p.px(58)}
	sys, mod := st.System, st.Modem
	p.part(&changed, "header", fmt.Sprint(sys.Callsign, sys.DMRId, sys.Profile, sys.UpdateVersion, sys.Modes, mod.Duplex, mod.ColorCode, mod.RXFreqHz, mod.TXFreqHz, mod.Connected), head,
		func(r rect) { p.header(r, st) })

	left, width := p.px(20), p.c.w-2*p.px(20)
	y := head.h + gap
	cardH := p.px(142)
	if len(slots) == 1 {
		cardH = p.px(176)
	}
	for _, i := range slots {
		s := st.Slots[i]
		var secs int
		if s.Active {
			secs = p.duration(i, s, now)
		} else if e := model.LastOnSlot(st.LastHeard, uint8(i+1), now); e != nil {
			if t := now.Add(e.ShownFor(now)); p.lastUntil.IsZero() || t.Before(p.lastUntil) {
				p.lastUntil = t
			}
			s = lastTalker(e)
			secs = int(e.DurationSec)
		}
		s.DurationSec = 0
		r := rect{left, y, width, cardH}
		p.part(&changed, fmt.Sprint("slot", i), fmt.Sprintf("%+v %d", s, secs), r, func(r rect) { p.slot(r, i+1, s, secs) })
		y += cardH + gap
	}

	footH := p.px(30)
	table := rect{left, y, width, p.c.h - footH - y}
	var key strings.Builder
	rows := st.LastHeard
	if len(rows) > 10 {
		rows = rows[:10]
	}
	for _, e := range rows {
		fmt.Fprintf(&key, "%d %s %v %s %s %s %s %s %s %v %.1f;", e.ID, e.TargetLabel(), e.Active, e.SrcCountry, e.SrcCallsign, e.SrcName, e.TalkerAlias, e.DstName, e.Timestamp, e.RSSIdBm, e.DurationSec)
	}
	p.part(&changed, "heard", key.String(), table, func(r rect) { p.heard(r, rows) })

	stats := systemStats(v)
	p.part(&changed, "footer", fmt.Sprint(v.Notice, stats), rect{0, p.c.h - footH, p.c.w, footH}, func(r rect) {
		size, y := p.px(15), r.y+p.px(20)
		if v.Notice != "" {
			s := fit(p.regular, size, v.Notice, r.w-2*left)
			p.c.text(p.regular, size, (r.w-p.regular.width(s, size))/2, y, s, p.t.muted)
			return
		}
		p.stats(rect{left, r.y, width, r.h}, y, stats)
	})
	return changed
}

// stat is one item of the bottom line. room holds the widest text expected for
// each value, so nothing moves when a value gets longer or shorter.
type stat struct {
	label string
	vals  []string
	room  []string
}

func systemStats(v View) []stat {
	sys := v.Status.System
	cpu, temp, mem, app, ip := "—", "", "—", "—", sys.IPAddress
	if v.CPUPercent >= 0 {
		cpu = fmt.Sprintf("%.0f%%", v.CPUPercent)
	}
	if sys.CPUTempC > 0 {
		temp = fmt.Sprintf("%.0f °C", sys.CPUTempC)
	}
	if sys.MemTotalMB > 0 {
		mem = fmt.Sprintf("%.0f / %.0f MB", sys.MemUsedMB, sys.MemTotalMB)
	}
	if sys.ProcMemMB > 0 {
		app = fmt.Sprintf("%.0f MB", sys.ProcMemMB)
	}
	if ip == "" || strings.HasPrefix(ip, "127.") {
		ip = "Not connected"
	}
	m := sys.UptimeSec / 60
	up := fmt.Sprintf("%dh %dm", m/60, m%60)
	if m >= 24*60 {
		up = fmt.Sprintf("%dd %dh %dm", m/1440, m/60%24, m%60)
	}
	return []stat{
		{"CPU", []string{cpu, temp}, []string{"100%", "100 °C"}},
		{"SYS MEM", []string{mem}, []string{"888 / 888 MB"}},
		{"APP MEM", []string{app}, []string{"888 MB"}},
		{"UPTIME", []string{up}, []string{"888d 23h 58m"}},
		{"IP", []string{ip}, []string{"188.188.188.188"}},
	}
}

func orDash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

// stats draws the items at fixed positions spread over the width of r. Displays
// too narrow for all of them leave out the memory of the app, then the uptime.
func (p *page) stats(r rect, y int, items []stat) {
	small, size, space := p.px(12), p.px(15), p.px(8)
	width := func(it stat) int {
		w := p.bold.width(it.label, small)
		for _, s := range it.room {
			w += space + p.regular.width(s, size)
		}
		return w
	}
	free := func() int {
		w := r.w
		for _, it := range items {
			w -= width(it)
		}
		return w
	}
	for _, drop := range []string{"APP MEM", "UPTIME"} {
		if free() < 2*space*(len(items)-1) {
			items = slices.DeleteFunc(items, func(it stat) bool { return it.label == drop })
		}
	}
	x, gap := r.x, max(space, free()/(len(items)-1))
	for _, it := range items {
		vx := x + p.bold.width(it.label, small) + space
		p.c.text(p.bold, small, x, y, it.label, p.t.dim)
		for i, s := range it.vals {
			p.c.text(p.regular, size, vx, y, s, p.t.text)
			vx += p.regular.width(it.room[i], size) + space
		}
		x += width(it) + gap
	}
}

// duration counts the seconds of a call on this machine's own clock, which
// keeps running evenly when the Pi corrects its time after booting.
func (p *page) duration(i int, s model.SlotActivity, now time.Time) int {
	call := fmt.Sprint(s.SrcID, s.DstID, s.StartedAt.UnixNano())
	if c := &p.started[i]; c.call != call {
		c.call = call
		c.since = now.Add(-time.Duration(s.DurationSec * float64(time.Second)))
	}
	return max(0, int(now.Sub(p.started[i].since).Seconds()))
}

func (p *page) pill(x, mid int, s string, fg, bg color) int {
	size := p.px(12)
	w, h := p.bold.width(s, size)+p.px(18), p.px(22)
	p.c.box(rect{x, mid - h/2, w, h}, h/2, max(1, p.px(1)), bg, mix(bg, fg, 0.4))
	p.c.text(p.bold, size, x+p.px(9), mid+p.px(4.4), s, fg)
	return x + w + p.px(8)
}

func mhz(hz uint32) string { return fmt.Sprintf("%.4f", float64(hz)/1e6) }

func (p *page) header(r rect, st model.FullStatus) {
	c := p.c
	c.fill(r, p.t.card)
	c.fill(rect{r.x, r.y + r.h - 1, r.w, 1}, p.t.border)
	x, mid := p.px(20), r.h/2
	icon := rect{x, mid - p.px(19), p.px(38), p.px(38)}
	c.box(icon, p.px(8), max(1, p.px(1)), mix(p.t.card, p.t.accent, 0.14), mix(p.t.card, p.t.accent, 0.45))
	p.tower(icon)
	x += icon.w + p.px(12)

	call := st.System.Callsign
	if call == "" {
		call = "N0CALL"
	}
	end := c.text(p.mono, p.px(21), x, p.px(26), call, p.t.text) + p.px(12)
	mode := "SIMPLEX"
	if st.Modem.Duplex {
		mode = "DUPLEX"
	}
	dmr, others := splitModes(st.System.Modes)
	if dmr {
		mode = "DMR " + mode
	}
	end = p.pill(end, p.px(19), mode, p.t.accent, mix(p.t.card, p.t.accent, 0.14))
	state, col := "MODEM READY", p.t.green
	if !st.Modem.Connected {
		state, col = "MODEM OFFLINE", p.t.red
	}
	w := p.bold.width(state, p.px(12)) + p.px(18)
	stateX := r.w - p.px(20) - w
	p.pill(stateX, mid, state, col, mix(p.t.card, col, 0.16))

	// The other modes, or how many there are if their names do not fit.
	if len(others) > 0 {
		for _, s := range []string{strings.ToUpper(strings.Join(others, " · ")), fmt.Sprintf("+%d", len(others))} {
			if end+p.bold.width(s, p.px(12))+p.px(18+8) <= stateX {
				end = p.pill(end, p.px(19), s, p.t.accent, mix(p.t.card, p.t.accent, 0.14))
				break
			}
		}
	}

	// An available update is on the second line. Small displays leave out
	// the DMR ID for it, and then the frequencies.
	freqs := fmt.Sprintf("RX %s / TX %s MHz", mhz(st.Modem.RXFreqHz), mhz(st.Modem.TXFreqHz))
	if dmr {
		freqs += fmt.Sprintf("  ·  CC %d", st.Modem.ColorCode)
	}
	line := fmt.Sprintf("ID %d  ·  %s", st.System.DMRId, freqs)
	if x+p.mono.width(line, p.px(13)) > r.w-p.px(10) {
		line = freqs
	}
	if v := st.System.UpdateVersion; v != "" {
		note := "Update available: " + v
		size, need := p.px(13), p.bold.width(note, p.px(12))+p.px(18+12+12)
		for _, s := range []string{line, freqs, ""} {
			if line = s; x+p.mono.width(s, size)+need <= stateX {
				break
			}
		}
		at := x
		if line != "" {
			at += p.mono.width(line, size) + p.px(12)
		}
		note = fit(p.bold, p.px(12), note, stateX-at-p.px(18+12))
		p.pill(at, p.px(42), note, p.t.accent, mix(p.t.card, p.t.accent, 0.14))
	}
	c.text(p.mono, p.px(13), x, p.px(46), line, p.t.muted)

	// The profile gets the room that is left, without its label if that is little.
	room := stateX - end - p.px(18+16)
	name := "Profile: " + st.System.Profile
	if p.bold.width(name, p.px(12)) > room {
		name = fit(p.bold, p.px(12), st.System.Profile, room)
	}
	if st.System.Profile != "" && room >= p.px(30) {
		p.pill(end, p.px(19), name, p.t.muted, p.t.surface)
	}
}

// splitModes takes DMR out of the modes that are turned on. Without any, the status
// is not known yet, and DMR is what a hotspot normally has.
func splitModes(modes []string) (dmr bool, others []string) {
	for _, m := range modes {
		if m == "DMR" {
			dmr = true
		} else {
			others = append(others, m)
		}
	}
	return dmr || len(modes) == 0, others
}

// tower draws the radio tower of the web interface's logo.
func (p *page) tower(r rect) {
	k := float32(r.w) * 0.58 / 24
	off := float32(r.w) * 0.21
	pt := func(x, y float32) point { return point{off + x*k, off + y*k, true} }
	arc := func(cx, cy, rad, from, to float64) []point {
		var out []point
		for i := 0; i <= 12; i++ {
			a := (from + (to-from)*float64(i)/12) * math.Pi / 180
			out = append(out, pt(float32(cx+rad*math.Cos(a)), float32(cy+rad*math.Sin(a))))
		}
		return out
	}
	p.c.stroke(r, 1.9*k, p.t.accent,
		arc(12, 9, 7.8, 145, 215), arc(12, 9, 4.2, 145, 215),
		arc(12, 9, 7.8, -35, 35), arc(12, 9, 4.2, -35, 35),
		[]point{pt(12, 10.4), pt(8.2, 21.5)}, []point{pt(12, 10.4), pt(15.8, 21.5)},
		[]point{pt(9.6, 17.5), pt(14.4, 17.5)}, []point{pt(6.8, 21.5), pt(17.2, 21.5)},
		arc(12, 9, 0.8, 0, 360))
}

// lastTalker is what an idle timeslot shows for a moment: its last call, not active.
func lastTalker(e *model.LastHeardEntry) model.SlotActivity {
	return model.SlotActivity{
		Mode: e.Mode, DstText: e.DstText, Slot: e.Slot, Direction: e.Direction, SrcID: e.SrcID, SrcCallsign: e.SrcCallsign, SrcName: e.SrcName,
		SrcCountry: e.SrcCountry, SrcPlace: e.SrcPlace, DstID: e.DstID, DstShown: e.DstShown, DstName: e.DstName, FLCO: e.FLCO,
		Network: e.Network, TalkerAlias: e.TalkerAlias, BER: e.BERPercent, Loss: e.LossPercent, RSSI: e.RSSIdBm,
		StartedAt: e.Timestamp,
	}
}

// slot draws a timeslot. If nobody is talking but s names a talker, that is the
// last one, shown dimmed.
func (p *page) slot(r rect, num int, s model.SlotActivity, secs int) {
	known := s.Known()
	strong, soft, accent := p.t.text, p.t.muted, p.t.accent
	if known && !s.Active {
		strong, soft, accent = p.t.muted, p.t.dim, p.t.muted
	}
	c := p.c
	edge, fill, state := p.t.strong, p.t.card, "LISTENING"
	switch {
	case s.Active && s.Direction == model.DirRF:
		edge, state = p.t.green, "RF RX"
	case s.Active:
		edge, state = p.t.amber, "NET TX"
	case known:
		state = "LAST TALKER"
	}
	if s.Active {
		fill = mix(p.t.card, edge, 0.10)
	}
	rad := p.px(10)
	c.round(r, rad, edge)
	c.box(rect{r.x + p.px(4), r.y, r.w - p.px(4), r.h}, rad, max(1, p.px(1)), fill, p.t.border)

	x, right := r.x+p.px(22), r.x+r.w-p.px(20)
	line := float64(r.h) / p.u
	top := r.y + p.px(line*0.155)
	label := fmt.Sprintf("TIMESLOT %d", num)
	if s.Mode != "" {
		label = strings.ToUpper(s.Mode)
	}
	c.text(p.mono, p.px(14), x, top+p.px(5), label, p.t.muted)
	pillFG, pillBG := p.t.muted, p.t.surface
	if s.Active {
		pillFG, pillBG = edge, mix(fill, edge, 0.16)
	}
	p.pill(x+p.mono.width(label, p.px(14))+p.px(12), top, state, pillFG, pillBG)
	if known && s.Network != "" {
		n := fit(p.bold, p.px(12), strings.ReplaceAll(s.Network, "_", " "), r.w/3)
		p.pill(right-p.bold.width(n, p.px(12))-p.px(18), top, n, p.t.muted, p.t.surface)
	}

	// Wide cards have a column in the middle for details about the talker.
	inner := right - x
	wide := float64(r.w) >= 850*p.u
	leftW, rightW := inner/2, inner/2-p.px(60)
	if wide {
		leftW, rightW = inner*37/100, inner*26/100
	}

	call, name, target, kind, callCol := "Idle", "Waiting for RF or network traffic", "—", "Standby", p.t.dim
	dur := "00:00"
	ber, loss, rssi := "—", "—", "—"
	more := "" // details after the name on narrow cards
	if known {
		callCol = strong
		call = s.SrcCallsign
		if call == "" {
			call = fmt.Sprint(s.SrcID)
		}
		if name = s.SrcName; name == "" {
			name = "Name not listed"
		}
		if !wide {
			id := ""
			if s.SrcID != 0 {
				id = fmt.Sprintf("ID %d", s.SrcID)
			}
			for _, v := range []string{s.SrcPlace, id, s.TalkerAlias} {
				if v != "" {
					more += "  ·  " + v
				}
			}
		}
		target, kind = s.TargetLabel(), s.DstName
		if kind == "" {
			kind = s.FLCO + " call"
		}
		dur = fmt.Sprintf("%02d:%02d", secs/60, secs%60)
		ber, loss = fmt.Sprintf("%.1f%%", s.BER), fmt.Sprintf("%.1f%%", s.Loss)
		if s.RSSI != 0 {
			rssi = fmt.Sprintf("%d dBm", s.RSSI)
		}
	}
	big := p.px(line * 0.25)
	base := r.y + p.px(line*0.475)
	callX := x
	if known && s.SrcCountry != "" {
		callX = p.country(s.SrcCountry, x, base, big*3/4, p.px(15), !s.Active) + p.px(12)
	}
	c.text(p.mono, big, callX, base, fit(p.mono, big, call, leftW-(callX-x)), callCol)
	mid := p.px(line * 0.19)
	target = fit(p.mono, mid, target, rightW)
	c.textRight(p.mono, mid, right, base, target, accent)
	sub := base + p.px(line*0.162)
	nameW := leftW
	if !wide {
		nameW = inner*2/3 - p.px(16)
		rightW = inner / 3
	}
	if known { // the name stands out, second only to the callsign
		end := c.text(p.bold, p.px(20), x, sub, fit(p.bold, p.px(20), name, nameW), strong)
		if room := x + nameW - end; more != "" && room > p.px(40) {
			c.text(p.regular, p.px(16), end, sub, fit(p.regular, p.px(16), more, room), soft)
		}
	} else {
		c.text(p.regular, p.px(16), x, sub, fit(p.regular, p.px(16), name, nameW), soft)
	}
	if wide && known {
		dx, small, size := x+inner*39/100, p.px(12), p.px(16)
		vx := dx + p.bold.width("LOCATION", small) + p.px(12)
		for i, d := range [3][2]string{{"LOCATION", s.SrcPlace}, {"DMR ID", fmt.Sprint(s.SrcID)}, {"ALIAS", s.TalkerAlias}} {
			y := sub - (2-i)*p.px(line*0.17)
			c.text(p.bold, small, dx, y, d[0], p.t.dim)
			c.text(p.regular, size, vx, y, fit(p.regular, size, orDash(d[1]), right-rightW-p.px(16)-vx), strong)
		}
	}
	c.textRight(p.regular, p.px(16), right, sub, fit(p.regular, p.px(16), kind, rightW), soft)

	c.fill(rect{x, r.y + p.px(line*0.69), right - x, 1}, p.t.border)
	vals := [4][2]string{{"BER", ber}, {"LOSS", loss}, {"RSSI", rssi}, {"DURATION", dur}}
	for i, v := range vals {
		vx := x + (right-x)*i/4
		by := r.y + p.px(line*0.87)
		end := c.text(p.bold, p.px(12), vx, by, v[0], p.t.dim)
		c.text(p.mono, p.px(17), end+p.px(10), by, v[1], strong)
	}
}

type column struct {
	title string
	width float64 // in multiples of the text size; flex columns share the rest
	flex  float64
	right bool
}

func (p *page) heard(r rect, rows []model.LastHeardEntry) {
	c := p.c
	c.box(r, p.px(10), max(1, p.px(1)), p.t.card, p.t.border)
	x, right := r.x+p.px(20), r.x+r.w-p.px(20)
	c.text(p.bold, p.px(16), x, r.y+p.px(24), "Last 10 Heard", p.t.text)

	headY := r.y + p.px(34)
	room := r.y + r.h - p.px(6) - headY
	rowH := min(max(room/11, p.px(23)), p.px(33))
	fits := max(0, room/rowH-1)
	size := rowH * 6 / 10

	zone, _ := time.Now().Zone()
	cols := []column{
		{title: "TIME " + zone, width: 6.2}, {title: "TS", width: 3.6}, {title: "DIR", width: 3.6},
		{title: "CALLSIGN", width: 8.6}, {title: "NAME / ALIAS", flex: 1}, {title: "TARGET", flex: 1.3},
		{title: "NETWORK", width: 9}, {title: "DUR", width: 4.4, right: true},
		{title: "LOSS", width: 4.2, right: true}, {title: "BER", width: 4.2, right: true},
		{title: "RSSI", width: 5.8, right: true},
	}
	// Small displays drop the technical columns first.
	fixed := func() (w float64) {
		for _, col := range cols {
			w += col.width
		}
		return w
	}
	for _, drop := range []string{"RSSI", "BER", "LOSS", "NETWORK", "DUR"} {
		if float64(right-x)/float64(size)-fixed() >= 20 {
			break
		}
		for i := range cols {
			if cols[i].title == drop {
				cols = append(cols[:i:i], cols[i+1:]...)
				break
			}
		}
	}
	rest := float64(right-x) - fixed()*float64(size)

	c.fill(rect{r.x + 1, headY, r.w - 2, rowH}, p.t.surface)
	each := func(fn func(col column, x, w int)) {
		pos := float64(x)
		for _, col := range cols {
			w := col.width*float64(size) + rest*col.flex/2.3
			fn(col, int(pos), int(w)-size/2)
			pos += w
		}
	}
	baseline := rowH*2/3 + 1
	each(func(col column, x, w int) {
		small := size * 8 / 10
		if col.right {
			c.textRight(p.bold, small, x+w, headY+baseline, col.title, p.t.dim)
		} else {
			c.text(p.bold, small, x, headY+baseline, fit(p.bold, small, col.title, w+size/3), p.t.dim)
		}
	})
	if len(rows) == 0 {
		s := "No transmissions recorded yet."
		c.text(p.regular, size, (p.c.w-p.regular.width(s, size))/2, headY+2*rowH+baseline, s, p.t.dim)
		return
	}
	for i, e := range rows[:min(len(rows), fits)] {
		y := headY + rowH*(i+1)
		if e.Active {
			c.fill(rect{r.x + 1, y, r.w - 2, rowH}, mix(p.t.card, p.t.accent, 0.10))
		}
		if i > 0 {
			c.fill(rect{x, y, right - x, 1}, p.t.border)
		}
		by := y + baseline
		each(func(col column, x, w int) { p.cell(col, x, w, by, size, e) })
	}
}

func (p *page) cell(col column, x, w, y, size int, e model.LastHeardEntry) {
	c := p.c
	put := func(f *font, s string, fg color) {
		s = fit(f, size, s, w)
		if col.right {
			c.textRight(f, size, x+w, y, s, fg)
		} else {
			c.text(f, size, x, y, s, fg)
		}
	}
	dirCol := p.t.amber
	if e.Direction == model.DirRF {
		dirCol = p.t.green
	}
	switch strings.Fields(col.title)[0] {
	case "TIME":
		put(p.regular, e.Timestamp.Local().Format("15:04:05"), p.t.muted)
	case "TS":
		s := e.Mode
		if s == "" {
			s = fmt.Sprint(e.Slot)
		}
		put(p.regular, s, p.t.text)
	case "DIR":
		put(p.bold, string(e.Direction), dirCol)
	case "CALLSIGN":
		s := e.SrcCallsign
		if s == "" {
			s = fmt.Sprint(e.SrcID)
		}
		if e.SrcCountry != "" {
			p.country(e.SrcCountry, x, y+size/7, size, size*3/4, false)
		}
		indent := size * 11 / 6 // the same for all rows, so callsigns line up
		c.text(p.mono, size, x+indent, y, fit(p.mono, size, s, w-indent), p.t.text)
	case "NAME":
		s := e.SrcName
		if s == "" {
			s = e.TalkerAlias
		}
		if s == "" {
			s = "—"
		}
		put(p.regular, s, p.t.text)
	case "TARGET":
		s := e.TargetLabel()
		end := c.text(p.bold, size, x, y, fit(p.bold, size, s, w), p.t.accent) + size/2
		if e.DstName != "" && end < x+w {
			c.text(p.regular, size, end, y, fit(p.regular, size, e.DstName, x+w-end), p.t.muted)
		}
	case "NETWORK":
		s := strings.ReplaceAll(e.Network, "_", " ")
		if s == "" {
			s = "Local RF"
		}
		put(p.regular, s, p.t.muted)
	case "DUR":
		if e.Active {
			put(p.bold, "LIVE", dirCol)
		} else {
			put(p.regular, fmt.Sprintf("%.1fs", e.DurationSec), p.t.text)
		}
	case "LOSS":
		put(p.regular, fmt.Sprintf("%.1f%%", e.LossPercent), p.t.text)
	case "BER":
		fg := p.t.green
		if e.BERPercent > 3 {
			fg = p.t.red
		} else if e.BERPercent > 1 {
			fg = p.t.amber
		}
		put(p.regular, fmt.Sprintf("%.1f%%", e.BERPercent), fg)
	case "RSSI":
		s := "—"
		if e.RSSIdBm != 0 {
			s = fmt.Sprintf("%d dBm", e.RSSIdBm)
		}
		put(p.regular, s, p.t.text)
	}
}
