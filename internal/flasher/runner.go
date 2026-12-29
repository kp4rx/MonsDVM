package flasher

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// CmdRunner executes an external command (such as stm32flash) and streams each
// stdout/stderr line (split on both '\n' and '\r') to onLine in real time.
type CmdRunner interface {
	Run(ctx context.Context, name string, args []string, onLine func(string)) error
}

// ExecRunner runs real OS commands via os/exec, streaming combined stdout and
// stderr line-by-line (splitting on both '\r' and '\n' so stm32flash carriage
// return progress updates arrive in real time).
type ExecRunner struct{}

// Run executes name with args under ctx and invokes onLine for every line of
// combined stdout/stderr output.
func (ExecRunner) Run(ctx context.Context, name string, args []string, onLine func(string)) error {
	cmd := exec.CommandContext(ctx, name, args...)

	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw

	if err := cmd.Start(); err != nil {
		_ = pr.Close()
		_ = pw.Close()
		return err
	}

	scanDone := make(chan struct{})
	go func() {
		defer close(scanDone)
		scanner := bufio.NewScanner(pr)
		scanner.Buffer(make([]byte, 4096), 64*1024)
		scanner.Split(splitCRorLF)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line != "" && onLine != nil {
				onLine(line)
			}
		}
	}()

	waitErr := cmd.Wait()
	_ = pw.Close()
	<-scanDone
	_ = pr.Close()

	return waitErr
}

// splitCRorLF is a bufio.SplitFunc that splits on '\r', '\n', or '\r\n' so
// stm32flash in-place progress updates emitted with '\r' stream immediately.
func splitCRorLF(data []byte, atEOF bool) (advance int, token []byte, err error) {
	if atEOF && len(data) == 0 {
		return 0, nil, nil
	}
	if i := bytes.IndexAny(data, "\r\n"); i >= 0 {
		adv := i + 1
		if data[i] == '\r' && i+1 < len(data) && data[i+1] == '\n' {
			adv = i + 2
		}
		return adv, data[:i], nil
	}
	if atEOF {
		return len(data), data, nil
	}
	return 0, nil, nil
}

// MockInvocation records a single command execution performed against MockRunner.
type MockInvocation struct {
	Name string
	Args []string
}

// MockRunner simulates stm32flash execution without invoking any external
// binary or touching hardware. It is used by Options.Mock and unit tests.
type MockRunner struct {
	mu sync.Mutex

	// ChipID defaults to 0x0410 (STM32F103 Medium-density).
	ChipID uint16
	// ChipName defaults to "STM32F10xxx Medium-density".
	ChipName string
	// BootloaderVerHex defaults to 0x22 (v2.2).
	BootloaderVerHex byte
	// RequiredGPIOSeq, if non-empty, causes Run to simulate "Failed to init device."
	// unless the `-i` argument matches RequiredGPIOSeq (useful for testing
	// automatic swapped-polarity fallback).
	RequiredGPIOSeq string
	// FailVerify simulates a verification failure during flashing.
	FailVerify bool
	// StepDelay optionally slows down simulated progress steps (0 in unit tests).
	StepDelay time.Duration

	// Invocations records every call made to Run.
	Invocations []MockInvocation
}

// NewMockRunner creates a realistic STM32F103 stm32flash simulator.
func NewMockRunner() *MockRunner {
	return &MockRunner{
		ChipID:           0x0410,
		ChipName:         "STM32F10xxx Medium-density",
		BootloaderVerHex: 0x22,
	}
}

// Run simulates stm32flash output and exit status for the given invocation.
func (m *MockRunner) Run(ctx context.Context, name string, args []string, onLine func(string)) error {
	argsCopy := append([]string(nil), args...)

	m.mu.Lock()
	m.Invocations = append(m.Invocations, MockInvocation{Name: name, Args: argsCopy})
	chipID := m.ChipID
	if chipID == 0 {
		chipID = 0x0410
	}
	chipName := m.ChipName
	if chipName == "" {
		chipName = ChipName(chipID)
	}
	blVer := m.BootloaderVerHex
	if blVer == 0 {
		blVer = 0x22
	}
	reqGPIO := m.RequiredGPIOSeq
	failVerify := m.FailVerify
	delay := m.StepDelay
	m.mu.Unlock()

	emit := func(line string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if onLine != nil {
			onLine(line)
		}
		if delay > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(delay):
			}
		}
		return nil
	}

	isUnlock := false
	verify := false
	baud := "115200"
	gpioSeq := ""
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-k":
			isUnlock = true
		case "-v":
			verify = true
		case "-b":
			if i+1 < len(args) {
				baud = args[i+1]
				i++
			}
		case "-i":
			if i+1 < len(args) {
				gpioSeq = args[i+1]
				i++
			}
		}
	}

	if err := emit("stm32flash 0.7"); err != nil {
		return err
	}
	if err := emit(fmt.Sprintf("Interface serial_posix: %s 8E1", baud)); err != nil {
		return err
	}

	if reqGPIO != "" && gpioSeq != reqGPIO {
		_ = emit("Failed to init device.")
		return errors.New("exit status 1")
	}

	if err := emit(fmt.Sprintf("Version      : 0x%02x", blVer)); err != nil {
		return err
	}
	if err := emit("Option 1     : 0x00"); err != nil {
		return err
	}
	if err := emit("Option 2     : 0x00"); err != nil {
		return err
	}
	if err := emit(fmt.Sprintf("Device ID    : 0x%04x (%s)", chipID, chipName)); err != nil {
		return err
	}
	if err := emit("- RAM        : Up to 20KiB  (512b reserved by bootloader)"); err != nil {
		return err
	}
	if err := emit("- Flash      : Up to 128KiB (size first sector: 4x1024)"); err != nil {
		return err
	}

	if isUnlock {
		if err := emit("Write-unprotecting flash"); err != nil {
			return err
		}
		if err := emit("Done."); err != nil {
			return err
		}
		return nil
	}

	if err := emit("Write to memory"); err != nil {
		return err
	}
	if err := emit("Erasing memory"); err != nil {
		return err
	}

	verb := "Wrote"
	if verify {
		verb = "Wrote and verified"
	}

	steps := []struct {
		addr uint32
		pct  float64
	}{
		{0x08000400, 25.00},
		{0x08000800, 50.00},
		{0x08000C00, 75.00},
		{0x08001000, 100.00},
	}

	for idx, st := range steps {
		if failVerify && verify && idx == 2 {
			_ = emit(fmt.Sprintf("Verification FAILED at address 0x%08x", st.addr))
			return errors.New("exit status 1")
		}
		suffix := ""
		if st.pct >= 100.0 {
			suffix = " Done."
		}
		line := fmt.Sprintf("%s address 0x%08x (%.2f%%)%s", verb, st.addr, st.pct, suffix)
		if err := emit(line); err != nil {
			return err
		}
	}

	if err := emit("Starting execution at address 0x08000000... done."); err != nil {
		return err
	}
	if err := emit("Resetting device... done."); err != nil {
		return err
	}
	return nil
}

// GetInvocations returns a snapshot of all recorded invocations.
func (m *MockRunner) GetInvocations() []MockInvocation {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]MockInvocation, len(m.Invocations))
	copy(out, m.Invocations)
	return out
}
