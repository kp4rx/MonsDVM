package dmrid

import (
	"strings"
	"testing"
)

func TestLookup(t *testing.T) {
	sample := `RADIO_ID,CALLSIGN,FIRST_NAME,LAST_NAME,CITY,STATE,COUNTRY
# comment
3188531	KP4RX	Carlos
1023007,VA3BOC,Hans,,Cornwall,Ontario,Canada
314379,W5XYZ,Alice,Smith,Dallas,TX,USA
1023009;VA3AMO;Rolando
3100741,KP4DSV,Jose,,Caguas,All Regions,Puerto Rico
5151725,DZ1RB,Radio Engineering Circle,,,National Capital Region,Philippines
2861234,TA1ABC,Ali,,Istanbul,,Türkiye
`
	l := NewLookup("")
	if err := l.LoadReader(strings.NewReader(sample)); err != nil {
		t.Fatalf("LoadReader: %v", err)
	}
	if l.Count() != 7 {
		t.Fatalf("expected 7 entries, got %d", l.Count())
	}
	cs, name, cc, ok := l.FindDetailed(3188531)
	if !ok || cs != "KP4RX" || name != "Carlos" || cc != "US" {
		t.Fatalf("unexpected lookup result: %q %q %q %v", cs, name, cc, ok)
	}
	if cs, name, cc, ok := l.FindDetailed(1023007); !ok || cs != "VA3BOC" || name != "Hans" || cc != "CA" {
		t.Fatalf("unexpected CSV single-name result: %q %q %q %v", cs, name, cc, ok)
	}
	if cs, name, cc, ok := l.FindDetailed(314379); !ok || cs != "W5XYZ" || name != "Alice Smith" || cc != "US" {
		t.Fatalf("unexpected CSV full-name result: %q %q %q %v", cs, name, cc, ok)
	}
	if cs, name, ok := l.Find(1023009); !ok || cs != "VA3AMO" || name != "Rolando" {
		t.Fatalf("unexpected semicolon result: %q %q %v", cs, name, ok)
	}
	if cs, _, cc, ok := l.FindDetailed(3100741); !ok || cs != "KP4DSV" || cc != "PR" {
		t.Fatalf("expected PR for Puerto Rico, got %q %q %v", cs, cc, ok)
	}
	if cs, _, cc, ok := l.FindDetailed(5151725); !ok || cs != "DZ1RB" || cc != "PH" {
		t.Fatalf("expected PH for Philippines, got %q %q %v", cs, cc, ok)
	}
	if cs, _, cc, ok := l.FindDetailed(2861234); !ok || cs != "TA1ABC" || cc != "TR" {
		t.Fatalf("expected TR for Türkiye, got %q %q %v", cs, cc, ok)
	}
	// Unknown ID still resolves country from ITU MCC prefix (262 = Germany)
	if _, _, cc, ok := l.FindDetailed(2629999); ok || cc != "DE" {
		t.Fatalf("expected MCC fallback DE for 2629999, got %q %v", cc, ok)
	}
	if got := l.FindCallsign(9999999); got != "9999999" {
		t.Fatalf("expected numeric fallback, got %q", got)
	}
}

func TestPlace(t *testing.T) {
	l := NewLookup("")
	err := l.LoadReader(strings.NewReader(`RADIO_ID,CALLSIGN,FIRST_NAME,LAST_NAME,CITY,STATE,COUNTRY
1000001,AA1AA,Ann,,Springfield,Example State,Canada
1000002,AA1AB,Bob,,Springfield,Example State,Canada
1000003,AA1AC,Cid,,Singapore,Singapore,Singapore
1000004,AA1AD,Dee,,,,Spain
1000005,AA1AE,Eve,,"Köln", ,Germany
1000006,AA1AF,Fay
`))
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[uint32]string{
		1000001: "Springfield, Example State, Canada", 1000002: "Springfield, Example State, Canada",
		1000003: "Singapore", 1000004: "Spain", 1000005: "Köln, Germany", 1000006: "", 1: "", 9999999: "",
	} {
		if got := l.Place(id); got != want {
			t.Errorf("Place(%d) = %q, want %q", id, got, want)
		}
	}
	if n := strings.Count(string(l.arena), "Springfield"); n != 1 {
		t.Errorf("a shared place is stored %d times", n)
	}
	if cs, name, ok := l.Find(1000005); !ok || cs != "AA1AE" || name != "Eve" {
		t.Errorf("Find = %q %q %v", cs, name, ok)
	}
}
