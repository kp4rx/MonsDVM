package hosts

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"strconv"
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

// text accepts a JSON string, number or null.
type text string

func (t *text) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		return nil
	}
	if b[0] == '"' {
		return json.Unmarshal(b, (*string)(t))
	}
	*t = text(b)
	return nil
}

// parseDVRef reads DVRef's JSON, with or without the outer "data" object.
func parseDVRef(k mode.Kind, port int, b []byte) (map[mode.Kind][]mode.Reflector, error) {
	type list struct {
		Reflectors []struct {
			Designator  text `json:"designator"`
			Name        text `json:"name"`
			Country     text `json:"country"`
			UseXX       bool `json:"use_xx_prefix"`
			Description text `json:"description"`
			DNS         text `json:"dns"`
			IPv4        text `json:"ipv4"`
			Port        text `json:"port"`
		} `json:"reflectors"`
	}
	var doc struct {
		list
		Data list `json:"data"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, err
	}
	in := doc.Data.Reflectors
	if len(in) == 0 {
		in = doc.Reflectors
	}
	if len(in) == 0 {
		return nil, errors.New("no reflectors in it")
	}
	out := make([]mode.Reflector, 0, len(in))
	for _, e := range in {
		id := strings.ToUpper(strings.TrimSpace(string(e.Designator)))
		if k == mode.KindM17 && !strings.HasPrefix(id, "M17-") && len(id) == 3 {
			id = "M17-" + id
		}
		host := strings.TrimSpace(string(e.IPv4))
		if host == "" {
			host = strings.TrimSpace(string(e.DNS))
		}
		p := port
		if n, err := strconv.Atoi(string(e.Port)); err == nil && n > 0 && n < 65536 {
			p = n
		}
		if !validID(id) || !validHost(host) {
			continue
		}
		name, country := clean(string(e.Name), 40), clean(string(e.Country), 30)
		if k == mode.KindYSF && country != "" {
			if e.UseXX { // the name the radio shows
				name = "XX-" + name
			} else if !strings.HasPrefix(strings.ToUpper(name), strings.ToUpper(country)) {
				name = country + "-" + name
			}
		}
		out = append(out, mode.Reflector{ID: id, Name: name, Description: clean(string(e.Description), 60),
			Country: country, Host: host, Port: p})
	}
	return map[mode.Kind][]mode.Reflector{k: out}, nil
}

// parseFCS reads "FCS00106;USA;FCS001 - USA;;;". The server follows from the ID.
func parseFCS(b []byte) (map[mode.Kind][]mode.Reflector, error) {
	var out []mode.Reflector
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Split(sc.Text(), ";")
		if len(f) < 2 {
			continue
		}
		id := strings.ToUpper(strings.TrimSpace(f[0]))
		if len(id) != 8 || !strings.HasPrefix(id, "FCS") || !validID(id) {
			continue
		}
		out = append(out, mode.Reflector{ID: id, Name: clean(f[1], 40), Host: strings.ToLower(id[:6]) + ".xreflector.net", Port: usualPort(mode.KindFCS)})
	}
	if len(out) == 0 {
		return nil, errors.New("no rooms in it")
	}
	return map[mode.Kind][]mode.Reflector{mode.KindFCS: out}, sc.Err()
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

// parseXLX reads "DCS001<TAB>192.0.2.1". Every XLX reflector is listed under a
// DCS, an XRF and a REF name. The REF ones are left out: those numbers belong
// to other reflectors.
func parseXLX(b []byte) (map[mode.Kind][]mode.Reflector, error) {
	out := map[mode.Kind][]mode.Reflector{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 2 || strings.HasPrefix(f[0], "#") {
			continue
		}
		id := strings.ToUpper(f[0])
		k, ok := dstarKind(id)
		if !ok || k == mode.KindREF || !validHost(f[1]) {
			continue
		}
		out[k] = append(out[k], mode.Reflector{ID: id, Name: id, Host: f[1], Port: usualPort(k)})
		if k == mode.KindDCS {
			x := "XLX" + id[3:]
			out[mode.KindXLX] = append(out[mode.KindXLX], mode.Reflector{ID: x, Name: x, Host: f[1], Port: usualPort(mode.KindXLX)})
		}
	}
	if len(out) == 0 {
		return nil, errors.New("no reflectors in it")
	}
	return out, sc.Err()
}

// parseDStarJSON reads the host list of G4KLX's DStarGateway.
func parseDStarJSON(b []byte) (map[mode.Kind][]mode.Reflector, error) {
	var doc struct {
		Reflectors []struct {
			Name string `json:"name"`
			IPv4 string `json:"ipv4"`
		} `json:"reflectors"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, err
	}
	out := map[mode.Kind][]mode.Reflector{}
	for _, e := range doc.Reflectors {
		id := strings.ToUpper(e.Name)
		if k, ok := dstarKind(id); ok && validHost(e.IPv4) {
			out[k] = append(out[k], mode.Reflector{ID: id, Name: id, Host: e.IPv4, Port: usualPort(k)})
		}
	}
	return out, nil
}
