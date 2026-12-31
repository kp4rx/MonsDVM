package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// build runs the real script with made-up data, without the Alpine files and without
// making an image.
func build(t *testing.T, env ...string) (dir, output string, err error) {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("the script needs the tar of macOS")
	}
	if testing.Short() {
		t.Skip("slow")
	}
	tmp := t.TempDir()
	program := filepath.Join(tmp, "monsdvm")
	c := exec.Command("go", "build", "-trimpath", "-o", program, "monsdvm/cmd/checkimage") // any small program for ARM
	c.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH=arm", "GOARM=6")
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	dir = filepath.Join(tmp, "card")
	c = exec.Command("bash", "../../alpine/build-sd-image.sh", "", dir)
	c.Env = append(append(os.Environ(), "MONSDVM_BINARY="+program, "TMPDIR="+tmp), env...)
	out, err := c.CombinedOutput()
	return dir, string(out), err
}

func TestImageForEverybody(t *testing.T) {
	dir, out, err := build(t)
	if err != nil || !strings.Contains(out, "Nothing personal found") {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, name := range []string{"wifi-example.txt", "usercfg.txt", "cmdline.txt", overlayName} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Error(err)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "usercfg.txt")); !strings.Contains(string(b), "\ndtoverlay=vc4-kms-v3d") {
		t.Error("the driver for monitors is off")
	}
	for name, rel := range map[string]string{
		"Wi-Fi": "wifi.txt", "key": "ssh-key.txt", "device": "monsdvm/device.json", "Mac": "boot/._x", "second overlay": "other.apkovl.tar.gz",
	} {
		file := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if found := checkCard(dir); len(found) != 1 || !strings.HasPrefix(found[0], rel) {
			t.Errorf("%s: %q", name, found)
		}
		os.Remove(file)
	}
}

func TestPersonalSettingsNeedPersonal(t *testing.T) {
	for _, env := range []string{"WIFI_PSK=12345678", "ROOT_PASSWORD=secret-1", "MONSDVM_CONFIG=x.json", "SSH_PUBKEY=ssh-ed25519 AAAA test"} {
		if _, out, err := build(t, env); err == nil || !strings.Contains(out, "is personal") {
			t.Errorf("%s: %v %s", env, err, out)
		}
	}
}

// The check finds each thing that a personal image has.
func TestPersonalImageIsRecognized(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "my.json")
	if err := os.WriteFile(cfg, []byte(`{"general":{"callsign":"T3ST"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	dir, out, err := build(t, "PERSONAL=1", "WIFI_SSID=Home", "WIFI_PSK=12345678", "HOTSPOT_HOSTNAME=monsdvm", "RSSI_FILE="+cfg,
		"ROOT_PASSWORD=secret-1", "SSH_PUBKEY=ssh-ed25519 AAAA test", "MONSDVM_CONFIG="+cfg)
	if err != nil || !strings.Contains(out, "PERSONAL image") {
		t.Fatalf("%v\n%s", err, out)
	}
	found := strings.Join(checkCard(dir), "\n")
	for _, want := range []string{
		"ssh-key.txt: does not belong", "monsdvm.json: is not the clean", "RSSI.dat: is not on the list", "root has a password",
		"has a Wi-Fi network", "runlevels/default/sshd: is an unexpected", `"PasswordAuthentication no" is missing`,
	} {
		if !strings.Contains(found, want) {
			t.Errorf("%q not found in\n%s", want, found)
		}
	}
}

func TestSSHKeyScript(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip(err)
	}
	card, home, bin := t.TempDir(), t.TempDir(), t.TempDir()
	started := filepath.Join(bin, "started")
	if err := os.WriteFile(filepath.Join(bin, "rc-service"), []byte("#!/bin/sh\necho \"$@\" > "+started+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(keys string) (saved string, on bool) {
		t.Helper()
		os.Remove(started)
		file := filepath.Join(card, "ssh-key.txt")
		os.Remove(file)
		if keys != "" {
			if err := os.WriteFile(file, []byte(keys), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		c := exec.Command("sh", "../../alpine/ssh-key.start")
		c.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "MONSDVM_CARD="+card, "MONSDVM_ROOT_HOME="+home)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		b, _ := os.ReadFile(filepath.Join(home, ".ssh/authorized_keys"))
		_, err := os.Stat(started)
		return string(b), err == nil
	}
	if _, on := run(""); on {
		t.Error("SSH without a key")
	}
	if got, on := run("# my key\r\nssh-ed25519 AAAA me\r\ncommand=\"x\" ssh-rsa AAAA\r\n"); !on || got != "ssh-ed25519 AAAA me\n" {
		t.Errorf("%v %q", on, got)
	}
	if got, on := run("a private text"); on || got != "" {
		t.Errorf("without a real key: %v %q", on, got)
	}
}
