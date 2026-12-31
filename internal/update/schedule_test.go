package update

import (
	"testing"
	"time"

	"monsdvm/internal/config"
)

func at(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestNext(t *testing.T) {
	for _, c := range []struct{ day, time, zone, after, want string }{
		{"sunday", "04:00", "UTC", "2026-12-30T12:00:00Z", "2027-01-03T04:00:00Z"},
		{"sunday", "04:00", "UTC", "2027-01-03T03:59:59Z", "2027-01-03T04:00:00Z"},
		{"sunday", "04:00", "UTC", "2027-01-03T04:00:00Z", "2027-01-10T04:00:00Z"},
		{"daily", "04:00", "UTC", "2026-12-31T04:00:00Z", "2027-01-01T04:00:00Z"},
		// Still Saturday in Puerto Rico.
		{"saturday", "23:00", "America/Puerto_Rico", "2027-01-03T02:00:00Z", "2027-01-03T03:00:00Z"},
		// Summer time begins on 2027-03-14 and ends on 2027-11-07.
		{"daily", "04:00", "America/New_York", "2027-03-13T12:00:00Z", "2027-03-14T08:00:00Z"},
		{"daily", "04:00", "America/New_York", "2027-11-06T12:00:00Z", "2027-11-07T09:00:00Z"},
	} {
		got := next(config.UpdateConfig{Day: c.day, Time: c.time, TimeZone: c.zone}, at(t, c.after))
		if !got.Equal(at(t, c.want)) {
			t.Errorf("%+v: got %v", c, got.UTC())
		}
	}
}

// Whatever the clocks do, each day has one time, also for times that are skipped
// or come twice.
func TestOncePerDayWhenClocksChange(t *testing.T) {
	for _, zone := range []string{"America/New_York", "Europe/Berlin", "Australia/Lord_Howe", "America/Havana", "Africa/Cairo"} {
		for _, hm := range []string{"00:00", "00:30", "01:30", "02:00", "02:30", "03:00"} {
			c := config.UpdateConfig{Day: "daily", Time: hm, TimeZone: zone}
			from := at(t, "2027-01-01T12:00:00Z")
			n := from
			for i := range 365 {
				last := n
				if n = next(c, n); n.Sub(last) > 26*time.Hour || i > 0 && n.Sub(last) < 22*time.Hour {
					t.Errorf("%s %s: %v after %v", zone, hm, n, last)
				}
			}
			if d := n.Sub(from); d < 364*24*time.Hour || d > 366*24*time.Hour {
				t.Errorf("%s %s: 365 times in %v", zone, hm, d)
			}
		}
	}
}

func TestDueWhenTheClockJumps(t *testing.T) {
	c := config.UpdateConfig{Day: "sunday", Time: "04:00", TimeZone: "UTC"}
	sunday := at(t, "2027-01-03T04:00:00Z")
	week := sunday.AddDate(0, 0, 7)
	for _, x := range []struct {
		name    string
		now     time.Time
		done    time.Time
		running time.Duration
		want    time.Time
	}{
		{"before", sunday.Add(-time.Minute), time.Time{}, time.Hour, sunday},
		{"jumped over it while running", sunday.Add(5 * time.Minute), time.Time{}, 10 * time.Minute, sunday},
		{"was off at that time", sunday.Add(5 * time.Minute), time.Time{}, 2 * time.Minute, week},
		{"too late", sunday.Add(3 * time.Hour), time.Time{}, 100 * time.Hour, week},
		{"had its turn", sunday.Add(5 * time.Minute), sunday, 10 * time.Hour, week},
		{"had its turn, clock put back", sunday.Add(-5 * time.Minute), sunday, 10 * time.Hour, week},
		{"clock was far ahead before", sunday.Add(-5 * time.Minute), sunday.AddDate(1, 0, 0), 10 * time.Hour, sunday},
	} {
		if got := due(c, x.now, x.done, x.running); !got.Equal(x.want) {
			t.Errorf("%s: got %v, want %v", x.name, got, x.want)
		}
	}
	if clockSet(at(t, "1970-01-01T00:01:00Z")) || !clockSet(sunday) {
		t.Error("clockSet")
	}
}
