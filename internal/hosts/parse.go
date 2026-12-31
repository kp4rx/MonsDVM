package hosts

import (
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"

	"monsdvm/internal/mode"
)

// usualPort is the port of a list whose entries have none.
func usualPort(k mode.Kind) int {
	switch k {
	case mode.KindREF:
		return 20001
	case mode.KindXRF:
		return 30001
	case mode.KindDCS, mode.KindXLX:
		return 30051
	case mode.KindFCS:
		return 62500
	case mode.KindYSF:
		return 42000
	case mode.KindP25:
		return 41000
	case mode.KindNXDN:
		return 41400
	case mode.KindM17:
		return 17000
	}
	return 0
}

// clean makes text from a list fit to display: one line without control
// characters, of limited length.
func clean(s string, limit int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == unicode.ReplacementChar {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) > limit {
		r = r[:limit]
	}
	return string(r)
}

// validHost accepts an address or a host name.
func validHost(s string) bool {
	if s == "" || len(s) > 253 {
		return false
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '.' && r != '-' && r != ':' && r != '_' {
			return false
		}
	}
	return true
}

func validID(s string) bool {
	return s != "" && len(s) <= 16 && !strings.ContainsFunc(s, func(r rune) bool {
		return (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_'
	})
}

// document is a file of the console (docs/remote-protocol.md, Lists).
type document struct {
	Format int                            `json:"format"`
	Name   string                         `json:"name"`
	Kinds  map[mode.Kind][]mode.Reflector `json:"kinds"`
}

// parse reads a file of the console. The console has checked it, but it could be
// something else on the way here.
func (s *source) parse(b []byte) (map[mode.Kind][]mode.Reflector, error) {
	var doc document
	if json.Unmarshal(b, &doc) != nil || doc.Format != 1 || doc.Name != s.name {
		return nil, errors.New("the server for lists sent something else than a list")
	}
	out := map[mode.Kind][]mode.Reflector{}
	for _, k := range s.kinds {
		l := make([]mode.Reflector, 0, len(doc.Kinds[k]))
		for _, r := range doc.Kinds[k] {
			if r.ID == "" || clean(r.ID, 40) != r.ID || !validHost(r.Host) || r.Port < 1 || r.Port > 65535 {
				continue
			}
			r.Name, r.Description, r.Country = clean(r.Name, 40), clean(r.Description, 60), clean(r.Country, 30)
			l = append(l, r)
		}
		if len(l) < s.min {
			return nil, fmt.Errorf("the list has only %d entries", len(l))
		}
		sortList(l)
		out[k] = l
	}
	return out, nil
}

func readBuiltin(name string, v any) error {
	f, err := builtin.Open("data/" + name + ".json.gz")
	if err != nil {
		return err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	b, err := io.ReadAll(zr)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// builtinList returns the copy of a list in the program, in the format of the console.
func builtinList(k mode.Kind) []mode.Reflector {
	if l := dmrServers()[k]; l != nil {
		return l
	}
	var doc document
	if readBuiltin(string(k), &doc) != nil {
		return nil
	}
	return doc.Kinds[k]
}

func dstarKind(id string) (mode.Kind, bool) {
	switch {
	case len(id) != 6 || !validID(id):
	case strings.HasPrefix(id, "REF"):
		return mode.KindREF, true
	case strings.HasPrefix(id, "XRF"):
		return mode.KindXRF, true
	case strings.HasPrefix(id, "DCS"):
		return mode.KindDCS, true
	}
	return "", false
}

// dstarLists returns the built-in D-Star reflectors: REF, XRF and DCS from the host
// list of DStarGateway, XLX as the console has it.
func dstarLists() map[mode.Kind][]mode.Reflector {
	out := map[mode.Kind][]mode.Reflector{mode.KindXLX: builtinList(mode.KindXLX)}
	var doc struct {
		Reflectors []struct {
			Name string `json:"name"`
			IPv4 string `json:"ipv4"`
		} `json:"reflectors"`
	}
	if readBuiltin("DStar_Hosts", &doc) != nil {
		return out
	}
	for _, e := range doc.Reflectors {
		id := strings.ToUpper(e.Name)
		if k, ok := dstarKind(id); ok && validHost(e.IPv4) {
			out[k] = append(out[k], mode.Reflector{ID: id, Name: id, Host: e.IPv4, Port: usualPort(k)})
		}
	}
	return out
}
