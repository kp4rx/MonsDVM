package update

import (
	"slices"
	"time"

	"monsdvm/internal/config"
)

// late is how long after the chosen time an update may still start, if the
// hotspot was running at that time but its clock was not set yet.
const late = time.Hour

// clockSet reports whether t can be the real time. A Pi has no clock and starts
// in the past until it gets the time from the network.
func clockSet(t time.Time) bool { return t.Year() >= 2026 }

// next returns the first chosen time after t. Each day has only one, also when
// the clocks change: a time that is skipped that day moves by an hour, and one
// that comes twice counts once.
func next(c config.UpdateConfig, t time.Time) time.Time {
	loc, err := time.LoadLocation(c.TimeZone)
	at, err2 := time.Parse("15:04", c.Time)
	day := slices.Index(config.UpdateDays, c.Day)
	if err != nil || err2 != nil || day < 0 {
		return time.Time{} // Normalize does not let this happen
	}
	y, m, d := t.In(loc).Date()
	for i := -1; ; i++ { // from the day before, because a skipped 00:00 can end up there
		if c.Day != "daily" && int(time.Date(y, m, d+i, 12, 0, 0, 0, loc).Weekday()) != day {
			continue
		}
		if n := time.Date(y, m, d+i, at.Hour(), at.Minute(), 0, 0, loc); n.After(t) {
			return n
		}
	}
}

// due returns the next time to install, or one that has just passed. running is
// how long the program has been running: what was due before that is not made up
// for. Times up to done have had their turn.
func due(c config.UpdateConfig, now, done time.Time, running time.Duration) time.Time {
	from := now.Add(-min(running, late))
	// If done is far in the future, the clock was wrong and has been put back.
	if done.After(from) && done.Sub(now) < 24*time.Hour {
		from = done
	}
	return next(c, from)
}
