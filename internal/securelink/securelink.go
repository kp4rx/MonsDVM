// Package securelink protects remote management messages end to end between a
// hotspot and a console. The MQTT server in between only passes them on: it can
// neither read nor change them. See docs/remote-protocol.md.
//
// SPDX-License-Identifier: GPL-2.0-only
package securelink

import (
	"bytes"
	"compress/gzip"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"io"
	"strings"
)

const (
	IDLen     = 10 // bytes; written as 20 hexadecimal digits
	SecretLen = 16

	// MaxPlain limits a message after decompression.
	MaxPlain = 2 << 20

	version    = 1
	codePrefix = "MDVM1"
)

// Topic names.
const topicBase = "monsdvm/v1/"

func TelemetryTopic(id string) string { return topicBase + "t/" + id + "/state" }
func RequestTopic(id string) string   { return topicBase + "r/" + id + "/req" }
func ResponseTopic(id string) string  { return topicBase + "r/" + id + "/rsp" }
func StatusTopic(id string) string    { return topicBase + "r/" + id + "/status" }

// UpdateTopic is where the console announces new versions of MonsDVM to all hotspots.
const UpdateTopic = topicBase + "update"

var ErrMessage = errors.New("message is damaged or was made with another key")

// NewSecret returns a new pairing secret in hexadecimal.
func NewSecret() string {
	b := make([]byte, SecretLen)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func checksum(b []byte) []byte {
	h := sha256.Sum256(append([]byte("monsdvm pairing v1\x00"), b...))
	return h[:2]
}

// PairingCode is what the user copies from the hotspot to the console. It is as
// secret as a password.
func PairingCode(id, secret string) (string, error) {
	i, err1 := hex.DecodeString(id)
	s, err2 := hex.DecodeString(secret)
	if err1 != nil || err2 != nil || len(i) != IDLen || len(s) != SecretLen {
		return "", errors.New("invalid device ID or secret")
	}
	raw := append(i, s...)
	raw = append(raw, checksum(raw)...)
	text := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw)
	out := codePrefix
	for len(text) > 0 {
		n := min(5, len(text))
		out += "-" + text[:n]
		text = text[n:]
	}
	return out, nil
}

// ParsePairingCode reads a code, ignoring case, spaces and dashes.
func ParsePairingCode(code string) (id, secret string, err error) {
	bad := errors.New("this is not a valid pairing code")
	code = strings.Map(func(r rune) rune {
		if r == '-' || r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			return -1
		}
		return r
	}, strings.ToUpper(code))
	code, ok := strings.CutPrefix(code, codePrefix)
	if !ok {
		return "", "", bad
	}
	raw, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(code)
	if err != nil || len(raw) != IDLen+SecretLen+2 {
		return "", "", bad
	}
	body := raw[:IDLen+SecretLen]
	if !bytes.Equal(checksum(body), raw[IDLen+SecretLen:]) {
		return "", "", bad
	}
	return hex.EncodeToString(body[:IDLen]), hex.EncodeToString(body[IDLen:]), nil
}

// Link encrypts and decrypts the messages of one hotspot.
type Link struct {
	request, response cipher.AEAD
	id                string
}

// New prepares a link. Each direction has its own key.
func New(id, secret string) (*Link, error) {
	s, err := hex.DecodeString(secret)
	if raw, e := hex.DecodeString(id); err != nil || e != nil || len(raw) != IDLen || len(s) != SecretLen {
		return nil, errors.New("invalid device ID or secret")
	}
	l := &Link{id: id}
	for _, d := range []struct {
		info string
		to   *cipher.AEAD
	}{{"monsdvm remote v1 request", &l.request}, {"monsdvm remote v1 response", &l.response}} {
		key, err := hkdf.Key(sha256.New, s, []byte(id), d.info, 32)
		if err != nil {
			return nil, err
		}
		block, err := aes.NewCipher(key)
		if err != nil {
			return nil, err
		}
		if *d.to, err = cipher.NewGCM(block); err != nil {
			return nil, err
		}
	}
	return l, nil
}

func (l *Link) SealRequest(plain []byte) ([]byte, error) {
	return seal(l.request, RequestTopic(l.id), plain)
}
func (l *Link) OpenRequest(msg []byte) ([]byte, error) {
	return open(l.request, RequestTopic(l.id), msg)
}
func (l *Link) SealResponse(plain []byte) ([]byte, error) {
	return seal(l.response, ResponseTopic(l.id), plain)
}
func (l *Link) OpenResponse(msg []byte) ([]byte, error) {
	return open(l.response, ResponseTopic(l.id), msg)
}

// A message is: version byte, 12-byte random nonce, AES-256-GCM of the gzipped
// text with the topic as additional data.
func seal(a cipher.AEAD, topic string, plain []byte) ([]byte, error) {
	if len(plain) > MaxPlain {
		return nil, errors.New("message too large")
	}
	var z bytes.Buffer
	w := gzip.NewWriter(&z)
	w.Write(plain)
	if err := w.Close(); err != nil {
		return nil, err
	}
	out := make([]byte, 1+a.NonceSize(), 1+a.NonceSize()+z.Len()+a.Overhead())
	out[0] = version
	rand.Read(out[1:])
	return a.Seal(out, out[1:], z.Bytes(), []byte(topic)), nil
}

func open(a cipher.AEAD, topic string, msg []byte) ([]byte, error) {
	n := 1 + a.NonceSize()
	if len(msg) < n || msg[0] != version {
		return nil, ErrMessage
	}
	z, err := a.Open(nil, msg[1:n], msg[n:], []byte(topic))
	if err != nil {
		return nil, ErrMessage
	}
	r, err := gzip.NewReader(bytes.NewReader(z))
	if err != nil {
		return nil, ErrMessage
	}
	plain, err := io.ReadAll(io.LimitReader(r, MaxPlain+1))
	if err != nil || len(plain) > MaxPlain {
		return nil, ErrMessage
	}
	return plain, nil
}
