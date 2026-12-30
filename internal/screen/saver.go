package screen

import (
	"fmt"
	"strings"
	"time"
)

const saverStep = 3 * time.Second // how often the screensaver moves

// saverDue reports whether the hotspot has been idle long enough. Calls count
// as activity, and so does changing a monitor setting, so the result is seen.
func (p *page) saverDue(v View, now time.Time) bool {
	st := v.Status
	var lastID uint64
	if len(st.LastHeard) > 0 {
		lastID = st.LastHeard[0].ID
	}
	mark := fmt.Sprint(lastID, v.Light, v.SaverAfter)
	if p.idleSince.IsZero() || mark != p.idleMark || st.Slots[0].Active || st.Slots[1].Active || v.Notice != "" {
		p.idleSince, p.idleMark = now, mark
		return false
	}
	return v.SaverAfter > 0 && now.Sub(p.idleSince) >= v.SaverAfter
}

// bounce moves back and forth between 0 and limit.
func bounce(distance, limit int) int {
	if limit <= 0 {
		return 0
	}
	if distance %= 2 * limit; distance > limit {
		return 2*limit - distance
	}
	return distance
}

// saver draws the station's data on black, drifting over the whole screen so
// that no pixel stays lit. The colors come from the current theme.
func (p *page) saver(v View, now time.Time) []rect {
	c, st := p.c, v.Status
	text, soft := p.t.text, p.t.muted
	if v.Light { // its text is too dark for a black background
		text, soft = p.t.card, p.t.border
	}
	p.t.bg = 0
	// Dimmed, because this may be showing for hours. The callsign stands out.
	text, soft = mix(text, 0, 0.30), mix(soft, 0, 0.42)
	p.t.accent, p.t.red = mix(p.t.accent, 0, 0.35), mix(p.t.red, 0, 0.30)

	call := st.System.Callsign
	if call == "" {
		call = "N0CALL"
	}
	sub, subCol := "MonsDVM", soft
	if !st.Modem.Connected {
		sub, subCol = "Modem offline", p.t.red
	}
	ip := "IP " + st.System.IPAddress
	if st.System.IPAddress == "" || strings.HasPrefix(st.System.IPAddress, "127.") {
		ip = "No network connection"
	}
	lines := []string{
		fmt.Sprintf("RX %s MHz", mhz(st.Modem.RXFreqHz)),
		fmt.Sprintf("TX %s MHz", mhz(st.Modem.TXFreqHz)),
		strings.TrimSuffix(fmt.Sprintf("CC %d · %s", st.Modem.ColorCode, st.System.Profile), " · "),
		ip,
	}

	big, mid, icon, gap := p.px(60), p.px(24), p.px(92), p.px(22)
	logo := icon * 3 / 4 // its width
	w := logo + gap + max(p.mono.width(call, big), p.regular.width(sub, mid))
	for _, s := range lines {
		w = max(w, p.mono.width(s, mid))
	}
	w = min(w+p.px(4), c.w)
	h := min(icon+p.px(20)+len(lines)*p.px(34), c.h)
	n := int(now.Sub(p.idleSince) / saverStep)
	at := rect{bounce(n*p.px(14), c.w-w), bounce(n*p.px(9), c.h-h), w, h}

	key := fmt.Sprint(at, call, sub, lines, v.Light)
	if p.saving && p.drawn["saver"] == key {
		return nil
	}
	changed := []rect{p.saverAt, at}
	if !p.saving {
		p.saving = true
		changed = []rect{{0, 0, c.w, c.h}}
	}
	c.fill(changed[0], 0)
	p.drawn = map[string]string{"saver": key} // the home page starts afresh
	p.saverAt = at

	// tower leaves a margin around the logo; here it lines up with the text.
	side := icon * 100 / 58
	p.tower(rect{at.x - side*21/100 - icon/8, at.y - side*21/100, side, side})
	x := at.x + logo + gap
	c.text(p.mono, big, x, at.y+p.px(52), call, text)
	c.text(p.regular, mid, x, at.y+p.px(86), sub, subCol)
	for i, s := range lines {
		c.text(p.mono, mid, at.x, at.y+icon+p.px(20)+i*p.px(34)+p.px(24), fit(p.mono, mid, s, w), soft)
	}
	return changed
}
