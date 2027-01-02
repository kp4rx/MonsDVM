package main

import (
	"strings"
	"testing"
)

func TestCompare(t *testing.T) {
	order := []string{"1.2_rc1-r0", "1.2-r0", "1.2-r1", "1.2-r10", "1.2_p1-r0", "1.2_p2-r0", "1.2.1-r0", "1.10-r0", "3.5.10-r0", "20261124-r0"}
	for i := range order {
		for j := range order {
			if c := compare(order[i], order[j]); (c < 0) != (i < j) || (c > 0) != (i > j) {
				t.Errorf("%s and %s: %d", order[i], order[j], c)
			}
		}
	}
}

func TestNewFixes(t *testing.T) {
	f := map[string][]string{"0": {"CVE-0"}, "1.0-r0": {"CVE-1"}, "1.1-r0": {"CVE-2 XSA-1", "CVE-3"}, "1.2-r0": {"CVE-4"}}
	if got := strings.Join(newFixes(f, "1.0-r0", "1.1-r3"), " "); got != "CVE-2 CVE-3" {
		t.Error(got)
	}
}
