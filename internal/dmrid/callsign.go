package dmrid

import "strings"

// BaseCallsign returns the callsign without a suffix such as "-RPT" or "/P".
func BaseCallsign(call string) string {
	call = strings.ToUpper(strings.TrimSpace(call))
	if i := strings.IndexAny(call, "-/ _."); i > 0 {
		call = call[:i]
	}
	return call
}

// ByCallsign returns the ID registered for a callsign, the first one if there
// are several. It reads the whole list, which takes some 20 ms on a Pi Zero.
func (l *Lookup) ByCallsign(call string) (id uint32, ok bool) {
	call = BaseCallsign(call)
	if len(call) < 3 || len(call) > 255 {
		return 0, false
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	for i := range l.entries {
		e := &l.entries[i]
		if int(e.csLen) == len(call) && string(l.arena[e.csOff:e.csOff+uint32(e.csLen)]) == call {
			return e.id, true
		}
	}
	return 0, false
}
