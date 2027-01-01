package main

import (
	"os"
	"strings"
	"testing"
)

// A plain go build must not call itself an older version.
func TestVersionFile(t *testing.T) {
	b, err := os.ReadFile("../../VERSION")
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.TrimSpace(string(b)); version != want {
		t.Errorf("version is %q in main.go and %q in VERSION", version, want)
	}
}
