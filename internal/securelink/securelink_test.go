package securelink

import (
	"bytes"
	"encoding/hex"
	"strings"
	"testing"
)

const (
	testID     = "00112233445566778899"
	testSecret = "000102030405060708090a0b0c0d0e0f"
	testCode   = "MDVM1-AAISE-M2EKV-THPCE-ZAAAQ-EAYEA-UDAOC-AJBIF-QYDIO-B5X74"
	testSealed = "012cebea64d0eb76334b6ebfd0ad970fbe8f9979fab7a333ebb596e995a1aa1e652544f2112a56ee6d66b83cb09c8bc47e0d186050306d8f622869cbb1f9e5" // a request with the text {"id":"1"}
)

func link(t *testing.T, id, secret string) *Link {
	t.Helper()
	l, err := New(id, secret)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestVectors(t *testing.T) {
	code, err := PairingCode(testID, testSecret)
	if err != nil || code != testCode {
		t.Fatalf("code %q, %v", code, err)
	}
	msg, _ := hex.DecodeString(testSealed)
	if got, err := link(t, testID, testSecret).OpenRequest(msg); err != nil || string(got) != `{"id":"1"}` {
		t.Fatalf("%q, %v", got, err)
	}
}

func TestPairingCode(t *testing.T) {
	typed := strings.ToLower(strings.ReplaceAll(testCode, "-", " "))
	if id, secret, err := ParsePairingCode(" " + typed + "\n"); err != nil || id != testID || secret != testSecret {
		t.Fatal(id, secret, err)
	}
	for _, bad := range []string{"", "MDVM1", testCode[:len(testCode)-1], strings.Replace(testCode, "A", "B", 1)} {
		if _, _, err := ParsePairingCode(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestSealOpen(t *testing.T) {
	a, b := link(t, testID, testSecret), link(t, testID, testSecret)
	plain := bytes.Repeat([]byte("hello "), 1000)
	msg, err := a.SealRequest(plain)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := b.OpenRequest(msg); err != nil || !bytes.Equal(got, plain) {
		t.Fatal(err)
	}
	if again, _ := a.SealRequest(plain); bytes.Equal(again, msg) {
		t.Error("nonce reused")
	}
	if _, err := b.OpenResponse(msg); err == nil {
		t.Error("a request was accepted as a response")
	}
	if _, err := link(t, "10112233445566778899", testSecret).OpenRequest(msg); err == nil {
		t.Error("accepted by another hotspot")
	}
	if _, err := link(t, testID, NewSecret()).OpenRequest(msg); err == nil {
		t.Error("accepted with another secret")
	}
	for i := range msg {
		bad := bytes.Clone(msg)
		bad[i] ^= 1
		if _, err := b.OpenRequest(bad); err == nil {
			t.Fatalf("changed byte %d accepted", i)
		}
		if _, err := b.OpenRequest(msg[:i]); err == nil {
			t.Fatalf("message cut at %d accepted", i)
		}
	}
	if _, err := a.SealRequest(make([]byte, MaxPlain+1)); err == nil {
		t.Error("oversized message accepted")
	}
}
