package screen

import (
	"fmt"
	"slices"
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
	ip := st.System.IPAddress
	if ip == "" || strings.HasPrefix(ip, "127.") {
		ip = "Not connected"
	}

	big, mid, small, icon, gap := p.px(60), p.px(24), p.px(15), p.px(92), p.px(22)
	logo := icon * 3 / 4 // its width
	headW := logo + gap + max(p.mono.width(call, big), p.regular.width(sub, mid))
	labelW := max(logo+gap, p.bold.width("PROFILE", small)+p.px(14))

	// The table under the callsign. Values are lined up in their own column.
	type row struct{ label, value string }
	var rows []row
	if st.System.Profile != "" {
		rows = append(rows, row{"PROFILE", st.System.Profile})
	}
	rows = append(rows, row{"RX", mhz(st.Modem.RXFreqHz) + " MHz"}, row{"TX", mhz(st.Modem.TXFreqHz) + " MHz"})
	if len(v.Modes) == 0 || slices.Contains(v.Modes, "DMR") {
		rows = append(rows, row{"CC", fmt.Sprint(st.Modem.ColorCode)})
	}
	if len(v.Modes) > 1 || (len(v.Modes) == 1 && v.Modes[0] != "DMR") {
		label, line := "MODES", ""
		for _, m := range v.Modes {
			next := strings.TrimPrefix(line+" · "+m, " · ")
			if line != "" && p.mono.width(next, mid) > max(headW-labelW, p.px(355)) {
				rows = append(rows, row{label, line})
				label, next = "", m
			}
			line = next
		}
		rows = append(rows, row{label, line})
	}
	rows = append(rows, row{"IP", ip})

	w := headW
	for _, r := range rows {
		w = max(w, labelW+p.mono.width(r.value, mid))
	}
	note := "" // an available update, small and dim below the rest
	if u := st.System.UpdateVersion; u != "" {
		note = "Update available: " + u
		w = max(w, p.regular.width(note, small))
	}
	w = min(w+p.px(4), c.w)
	top, step := icon+p.px(26), p.px(34)
	h := top + len(rows)*step
	if note != "" {
		h += p.px(28)
	}
	h = min(h, c.h)
	n := int(now.Sub(p.idleSince) / saverStep)
	at := rect{bounce(n*p.px(14), c.w-w), bounce(n*p.px(9), c.h-h), w, h}

	key := fmt.Sprint(at, call, sub, rows, note, v.Light)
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
	c.fill(rect{at.x, at.y + icon + p.px(9), w, max(1, p.px(1))}, mix(soft, 0, 0.55))
	for i, r := range rows {
		y := at.y + top + i*step + p.px(24)
		c.text(p.bold, small, at.x, y, r.label, mix(soft, 0, 0.25))
		c.text(p.mono, mid, at.x+labelW, y, fit(p.mono, mid, r.value, w-labelW), soft)
	}
	if note != "" {
		c.text(p.regular, small, at.x, at.y+top+len(rows)*step+p.px(20), fit(p.regular, small, note, w), mix(soft, 0, 0.25))
	}
	return changed
}
