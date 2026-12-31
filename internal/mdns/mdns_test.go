package mdns

import (
	"encoding/binary"
	"net"
	"testing"
)

func query(id, typ, class uint16, names ...string) []byte {
	p := make([]byte, 12)
	binary.BigEndian.PutUint16(p, id)
	p[5] = byte(len(names))
	for _, n := range names {
		p = append(p, encode(n)...)
		p = binary.BigEndian.AppendUint16(p, typ)
		p = binary.BigEndian.AppendUint16(p, class)
	}
	return p
}

func TestQuestions(t *testing.T) {
	const name = "monsdvm.local"
	for what, c := range map[string]struct {
		packet     []byte
		ok, direct bool
	}{
		"address":         {query(0, typeA, classIN, name), true, false},
		"other case":      {query(0, typeA, classIN, "MonsDVM.local"), true, false},
		"direct answer":   {query(0, typeA, classIN|unique, name), true, true},
		"anything":        {query(0, typeAny, classIN, name), true, false},
		"second question": {query(0, typeA, classIN, "printer.local", name), true, false},
		"IPv6 only":       {query(0, 28, classIN, name), false, false},
		"somebody else":   {query(0, typeA, classIN, "monsdvm-2.local"), false, false},
		"an answer":       {answer(name, net.IPv4(192, 0, 2, 1), 0, nil), false, false},
		"cut off":         {query(0, typeA, classIN, name)[:20], false, false},
		"endless name":    {append([]byte{0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0}, 0xC0, 12), false, false},
		"empty":           {nil, false, false},
	} {
		if q, ok := asked(c.packet, name); ok != c.ok || q.direct != c.direct {
			t.Errorf("%s: %v %+v", what, ok, q)
		}
	}
	q, _ := asked(query(7, typeA, classIN, name), name)
	if q.id != 7 {
		t.Errorf("id %d", q.id)
	}
	a := answer(name, net.IPv4(192, 0, 2, 9), q.id, q.raw)
	if binary.BigEndian.Uint16(a) != 7 || a[5] != 1 || !owner(a, name).Equal(net.IPv4(192, 0, 2, 9)) {
		t.Errorf("answer % x", a)
	}
	if ip := owner(answer(name, net.IPv4(192, 0, 2, 9), 0, nil), "other.local"); ip != nil {
		t.Errorf("wrong owner %v", ip)
	}
}

func FuzzPackets(f *testing.F) {
	f.Add(query(1, typeA, classIN, "monsdvm.local"))
	f.Add(answer("monsdvm.local", net.IPv4(192, 0, 2, 1), 1, nil))
	f.Fuzz(func(t *testing.T, p []byte) {
		asked(p, "monsdvm.local")
		owner(p, "monsdvm.local")
	})
}

func TestLabel(t *testing.T) {
	for in, want := range map[string]string{"": "monsdvm", "localhost": "monsdvm", "MonsDVM": "monsdvm", "shack pi_2.lan": "shackpi2", "-x-": "x"} {
		if got := Label(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
