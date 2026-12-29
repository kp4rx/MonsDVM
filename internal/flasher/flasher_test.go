package flasher

import (
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func makeValidBin(size int) []byte {
	if size < 8 {
		size = 8
	}
	buf := make([]byte, size)
	// Valid STM32F103 ARM Cortex-M vector table:
	// Initial SP = 0x20005000 (20KB SRAM top)
	// Reset_Handler = 0x08000145 (Flash Thumb entry)
	binary.LittleEndian.PutUint32(buf[0:4], 0x20005000)
	binary.LittleEndian.PutUint32(buf[4:8], 0x08000145)
	for i := 8; i < len(buf); i++ {
		buf[i] = byte(i & 0xFF)
	}
	return buf
}

func makeHexRecord(addr uint16, recType byte, payload []byte) string {
	raw := make([]byte, 4+len(payload)+1)
	raw[0] = byte(len(payload))
	raw[1] = byte(addr >> 8)
	raw[2] = byte(addr)
	raw[3] = recType
	copy(raw[4:], payload)
	var sum byte
	for _, b := range raw[:len(raw)-1] {
		sum += b
	}
	raw[len(raw)-1] = byte(-sum)
	return fmt.Sprintf(":%X", raw)
}

func TestParseFirmware_IntelHEXAndBin(t *testing.T) {
	// Build an Intel HEX with 04 extended linear address (0x0800 -> 0x08000000),
	// a 4-byte gap between 0x0008 and 0x000C (filled with 0xFF), 05 start addr, and 01 EOF.
	vec := makeValidBin(8)
	tail := []byte{0xDE, 0xAD, 0xBE, 0xEF}
	hexLines := []string{
		makeHexRecord(0x0000, 0x04, []byte{0x08, 0x00}),
		makeHexRecord(0x0000, 0x00, vec),
		makeHexRecord(0x000C, 0x00, tail),
		makeHexRecord(0x0000, 0x05, []byte{0x08, 0x00, 0x01, 0x45}),
		makeHexRecord(0x0000, 0x01, nil),
	}
	hexData := []byte(strings.Join(hexLines, "\r\n") + "\r\n")

	baseAddr, bin, format, err := ParseFirmware(hexData)
	if err != nil {
		t.Fatalf("ParseFirmware(hex) error = %v", err)
	}
	if format != "hex" {
		t.Fatalf("format = %q, want %q", format, "hex")
	}
	if baseAddr != 0x08000000 {
		t.Fatalf("baseAddr = 0x%08X, want 0x08000000", baseAddr)
	}
	if len(bin) != 16 {
		t.Fatalf("len(bin) = %d, want 16", len(bin))
	}
	// Verify gap 8..11 is 0xFF.
	for i := 8; i < 12; i++ {
		if bin[i] != 0xFF {
			t.Fatalf("gap byte[%d] = 0x%02X, want 0xFF", i, bin[i])
		}
	}
	if err := ValidateVectorTable(baseAddr, bin); err != nil {
		t.Fatalf("ValidateVectorTable() error = %v", err)
	}

	// Bad checksum must be rejected.
	badHex := strings.Replace(hexLines[1], hexLines[1][len(hexLines[1])-2:], "00", 1)
	if badHex == hexLines[1] {
		badHex = hexLines[1][:len(hexLines[1])-2] + "FF"
	}
	badHexData := []byte(strings.Join([]string{hexLines[0], badHex, hexLines[4]}, "\n"))
	if _, _, _, err := ParseFirmware(badHexData); err == nil {
		t.Fatal("expected checksum error for corrupted Intel HEX")
	}

	// Raw .bin with invalid vector table must fail ValidateVectorTable.
	badBin := make([]byte, 32)
	binary.LittleEndian.PutUint32(badBin[0:4], 0x12345678)
	binary.LittleEndian.PutUint32(badBin[4:8], 0x99999999)
	bAddr, parsedBin, bFmt, err := ParseFirmware(badBin)
	if err != nil {
		t.Fatalf("ParseFirmware(bin) unexpected error: %v", err)
	}
	if bFmt != "bin" || bAddr != DefaultBaseAddr {
		t.Fatalf("got (%q, 0x%08X), want (bin, 0x%08X)", bFmt, bAddr, DefaultBaseAddr)
	}
	if err := ValidateVectorTable(bAddr, parsedBin); err == nil {
		t.Fatal("expected ValidateVectorTable error for invalid SP/Reset_Handler")
	}

	// Oversized binary (>512KB) rejected.
	tooBig := make([]byte, MaxFirmwareSize+1)
	if _, _, _, err := ParseFirmware(tooBig); err == nil {
		t.Fatal("expected error for firmware exceeding MaxFirmwareSize")
	}
}

func TestDetectGPIOBase(t *testing.T) {
	// Simulate Raspberry Pi Zero W on Linux 6.6+ where pinctrl-bcm2835 has base 512.
	tmp := t.TempDir()
	chipDir := filepath.Join(tmp, "gpiochip512")
	if err := os.MkdirAll(chipDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(chipDir, "base"), []byte("512\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(chipDir, "label"), []byte("pinctrl-bcm2835\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(chipDir, "ngpio"), []byte("54\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if got := DetectGPIOBase(tmp); got != 512 {
		t.Fatalf("DetectGPIOBase = %d, want 512", got)
	}
	if got := FormatGPIOSequence(20, 21, 512); got != "532,-533,533:-532,533" {
		t.Fatalf("FormatGPIOSequence = %q, want %q", got, "532,-533,533:-532,533")
	}
	if got := FormatGPIOSequence(20, 21, 0); got != "20,-21,21:-20,21" {
		t.Fatalf("FormatGPIOSequence = %q, want %q", got, "20,-21,21:-20,21")
	}
	if got := DetectGPIOBase(filepath.Join(tmp, "nonexistent")); got != 0 {
		t.Fatalf("DetectGPIOBase(nonexistent) = %d, want 0", got)
	}
}

func TestFlash_MockSuccessAndProgress(t *testing.T) {
	img := makeValidBin(4096)
	opts := DefaultOptions()
	opts.Mock = true

	var stages []string
	var last Progress
	opts.OnProgress = func(p Progress) {
		stages = append(stages, p.Stage)
		last = p
	}

	res, err := Flash(context.Background(), img, opts)
	if err != nil {
		t.Fatalf("Flash(mock) error = %v", err)
	}
	if res.ChipID != 0x0410 {
		t.Errorf("ChipID = 0x%04X, want 0x0410", res.ChipID)
	}
	if res.BootloaderVer != "2.2" {
		t.Errorf("BootloaderVer = %q, want %q", res.BootloaderVer, "2.2")
	}
	if res.Format != "bin" {
		t.Errorf("Format = %q, want bin", res.Format)
	}
	if !res.Verified {
		t.Errorf("Verified = false, want true")
	}
	if res.SwappedPins {
		t.Errorf("SwappedPins = true, want false")
	}
	if res.BytesWritten != len(img) {
		t.Errorf("BytesWritten = %d, want %d", res.BytesWritten, len(img))
	}
	if last.Stage != "done" || last.Percent != 100 {
		t.Errorf("final progress = (%q, %d%%), want (done, 100%%)", last.Stage, last.Percent)
	}

	for _, wantStage := range []string{"entering_bootloader", "syncing", "identifying", "erasing", "writing", "verifying", "rebooting", "done"} {
		if !slices.Contains(stages, wantStage) {
			t.Errorf("expected stage %q in progress stages %v", wantStage, stages)
		}
	}
}

func TestFlash_SwappedPolarityAutoRetry(t *testing.T) {
	img := makeValidBin(2048)
	base := 512
	mock := NewMockRunner()
	// Require swapped pins (BOOT0=21, NRST=20) with gpiochip base 512.
	mock.RequiredGPIOSeq = FormatGPIOSequence(21, 20, base)

	opts := DefaultOptions()
	opts.Runner = mock
	opts.GPIOBaseOffset = &base
	opts.AutoSwapPolarity = true
	opts.Unlock = true

	res, err := Flash(context.Background(), img, opts)
	if err != nil {
		t.Fatalf("Flash() with swapped polarity error = %v", err)
	}
	if !res.SwappedPins {
		t.Fatal("expected SwappedPins = true")
	}
	if res.Boot0PinUsed != 21 || res.ResetPinUsed != 20 {
		t.Fatalf("pins used = (%d, %d), want (21, 20)", res.Boot0PinUsed, res.ResetPinUsed)
	}
	if res.GPIOBaseOffset != 512 {
		t.Fatalf("GPIOBaseOffset = %d, want 512", res.GPIOBaseOffset)
	}

	invs := mock.GetInvocations()
	// Invocation 0: best-effort unlock (-k)
	// Invocation 1: default polarity (20, 21) -> fails
	// Invocation 2: swapped polarity (21, 20) -> succeeds
	if len(invs) != 3 {
		t.Fatalf("expected 3 invocations (unlock + default + swapped), got %d: %+v", len(invs), invs)
	}
	if !slices.Contains(invs[0].Args, "-k") {
		t.Errorf("invocation 0 missing -k: %v", invs[0].Args)
	}
	if !slices.Contains(invs[1].Args, "532,-533,533:-532,533") {
		t.Errorf("invocation 1 missing default gpio seq: %v", invs[1].Args)
	}
	if !slices.Contains(invs[2].Args, "533,-532,532:-533,532") {
		t.Errorf("invocation 2 missing swapped gpio seq: %v", invs[2].Args)
	}
}

func TestFlash_VerifyFailureReported(t *testing.T) {
	img := makeValidBin(2048)
	mock := NewMockRunner()
	mock.FailVerify = true

	opts := DefaultOptions()
	opts.Runner = mock
	opts.AutoSwapPolarity = false

	var last Progress
	opts.OnProgress = func(p Progress) { last = p }

	_, err := Flash(context.Background(), img, opts)
	if err == nil {
		t.Fatal("expected error when verification fails")
	}
	if !strings.Contains(err.Error(), "Verification FAILED") {
		t.Errorf("error = %q, expected to mention Verification FAILED", err.Error())
	}
	if last.Stage != "error" || last.Error == "" {
		t.Errorf("last progress = %+v, want stage=error with non-empty Error", last)
	}
}

func TestFlash_STM32F405AndArgs(t *testing.T) {
	// Verify STM32F405 parsing + exact stm32flash argument vector.
	img := makeValidBin(1024)
	mock := &MockRunner{
		ChipID:           0x0413,
		ChipName:         "STM32F405xx/07xx/15xx/17xx",
		BootloaderVerHex: 0x31,
	}

	base := 0
	opts := DefaultOptions()
	opts.Runner = mock
	opts.GPIOBaseOffset = &base
	opts.Port = "/dev/ttyAMA0"
	opts.Baud = 115200

	res, err := Flash(context.Background(), img, opts)
	if err != nil {
		t.Fatalf("Flash() error = %v", err)
	}
	if res.ChipID != 0x0413 || res.BootloaderVer != "3.1" {
		t.Fatalf("got chip=0x%04X ver=%q, want 0x0413 ver=3.1", res.ChipID, res.BootloaderVer)
	}

	invs := mock.GetInvocations()
	if len(invs) != 1 {
		t.Fatalf("expected 1 invocation, got %d", len(invs))
	}
	args := invs[0].Args
	// Expect: -b 115200 -v -w <tmpfile> -g 0x0 -R -i 20,-21,21:-20,21 /dev/ttyAMA0
	if len(args) != 11 {
		t.Fatalf("unexpected args (%d): %v", len(args), args)
	}
	if args[0] != "-b" || args[1] != "115200" || args[2] != "-v" || args[3] != "-w" ||
		!strings.HasSuffix(args[4], ".bin") || args[5] != "-g" || args[6] != "0x0" ||
		args[7] != "-R" || args[8] != "-i" || args[9] != "20,-21,21:-20,21" || args[10] != "/dev/ttyAMA0" {
		t.Fatalf("unexpected stm32flash args: %v", args)
	}
}

func TestCheckAvailable(t *testing.T) {
	// Non-existent explicit path returns false.
	if p, ok := CheckAvailable("/nonexistent/path/to/stm32flash"); ok || p != "" {
		t.Fatalf("CheckAvailable(nonexistent) = (%q, %v), want (\"\", false)", p, ok)
	}

	// Executable file in temp dir returns true.
	tmp := t.TempDir()
	fakeBin := filepath.Join(tmp, "stm32flash")
	if err := os.WriteFile(fakeBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if p, ok := CheckAvailable(fakeBin); !ok || p != fakeBin {
		t.Fatalf("CheckAvailable(%q) = (%q, %v), want (%q, true)", fakeBin, p, ok, fakeBin)
	}
}

func TestExecRunner_StreamingCRAndLF(t *testing.T) {
	// Use /bin/sh printf with both \r and \n to test real-time ExecRunner splitting.
	var lines []string
	err := ExecRunner{}.Run(
		context.Background(),
		"/bin/sh",
		[]string{"-c", `printf 'Line 1\nWrote address 0x08000400 (50.00%%)\rWrote address 0x08000800 (100.00%%) Done.\r\n'`},
		func(line string) {
			lines = append(lines, line)
		},
	)
	if err != nil {
		t.Fatalf("ExecRunner.Run error = %v", err)
	}
	want := []string{
		"Line 1",
		"Wrote address 0x08000400 (50.00%)",
		"Wrote address 0x08000800 (100.00%) Done.",
	}
	if !slices.Equal(lines, want) {
		t.Fatalf("lines = %#v, want %#v", lines, want)
	}
}

func TestFlash_IntelHEXTempFileAndCleanup(t *testing.T) {
	vec := makeValidBin(8)
	hexData := []byte(strings.Join([]string{
		makeHexRecord(0x0000, 0x04, []byte{0x08, 0x00}),
		makeHexRecord(0x0000, 0x00, vec),
		makeHexRecord(0x0000, 0x01, nil),
	}, "\n") + "\n")

	mock := NewMockRunner()
	opts := DefaultOptions()
	opts.Runner = mock

	res, err := Flash(context.Background(), hexData, opts)
	if err != nil {
		t.Fatalf("Flash(hex) error = %v", err)
	}
	if res.Format != "hex" {
		t.Fatalf("Format = %q, want hex", res.Format)
	}
	invs := mock.GetInvocations()
	if len(invs) != 1 {
		t.Fatalf("expected 1 invocation, got %d", len(invs))
	}
	var tmpPath string
	for i := 0; i < len(invs[0].Args)-1; i++ {
		if invs[0].Args[i] == "-w" {
			tmpPath = invs[0].Args[i+1]
			break
		}
	}
	if !strings.HasSuffix(tmpPath, ".hex") {
		t.Fatalf("expected temp file with .hex extension, got %q", tmpPath)
	}
	if _, err := os.Stat(tmpPath); !os.IsNotExist(err) {
		t.Fatalf("expected temp file %q to be removed after Flash", tmpPath)
	}
}
