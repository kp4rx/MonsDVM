package flasher

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"time"
)

const (
	DefaultPort     = "/dev/ttyAMA0"
	DefaultBaud     = 115200
	DefaultBoot0Pin = 20
	DefaultResetPin = 21
)

// Progress represents a real-time status snapshot emitted during Flash.
type Progress struct {
	Stage         string `json:"stage"`
	Percent       int    `json:"percent"`
	Message       string `json:"message"`
	ChipID        uint16 `json:"chip_id,omitempty"`
	ChipName      string `json:"chip_name,omitempty"`
	BootloaderVer string `json:"bootloader_ver,omitempty"`
	BytesWritten  int    `json:"bytes_written"`
	TotalBytes    int    `json:"total_bytes"`
	Error         string `json:"error,omitempty"`
}

// Options configures a modem firmware flash operation.
type Options struct {
	// STM32FlashPath overrides the path to the stm32flash binary.
	// When empty, stm32flash is located via PATH.
	STM32FlashPath string
	// Port is the serial device path (default "/dev/ttyAMA0").
	Port string
	// Baud is the UART baud rate passed via `-b` (default 115200).
	Baud int
	// Boot0Pin is the Raspberry Pi BCM GPIO pin wired to STM32 BOOT0 (default 20).
	Boot0Pin int
	// ResetPin is the Raspberry Pi BCM GPIO pin wired to STM32 NRST (default 21).
	ResetPin int
	// GPIOBaseOffset optionally overrides the Linux sysfs gpiochip base offset.
	// When nil, DetectGPIOBase("/sys/class/gpio") is used automatically.
	GPIOBaseOffset *int
	// DisableGPIO omits the `-i` GPIO bootloader entry/exit argument.
	DisableGPIO bool
	// AutoSwapPolarity retries with swapped (ResetPin, Boot0Pin) if the first
	// flash attempt fails (matches WPSD handling of reversed vendor dual hats).
	AutoSwapPolarity bool
	// Verify passes `-v` to stm32flash to verify written flash pages.
	Verify bool
	// Unlock runs a best-effort `stm32flash -k` write-unprotect before flashing.
	Unlock bool
	// SkipVectorCheck skips ARM Cortex-M vector table sanity validation.
	SkipVectorCheck bool
	// Mock simulates a complete stm32flash run in memory without requiring
	// stm32flash or hardware (safe for macOS development and UI testing).
	Mock bool
	// Runner optionally injects a custom CmdRunner (primarily for tests).
	Runner CmdRunner
	// OnProgress receives real-time progress updates throughout the flash.
	OnProgress func(Progress)
}

// Result summarizes a completed firmware flash operation.
type Result struct {
	BinaryPath     string        `json:"binary_path"`
	BaseAddr       uint32        `json:"base_addr"`
	Format         string        `json:"format"`
	ChipID         uint16        `json:"chip_id"`
	ChipName       string        `json:"chip_name"`
	BootloaderVer  string        `json:"bootloader_ver"`
	BytesWritten   int           `json:"bytes_written"`
	Verified       bool          `json:"verified"`
	SwappedPins    bool          `json:"swapped_pins"`
	Boot0PinUsed   int           `json:"boot0_pin_used"`
	ResetPinUsed   int           `json:"reset_pin_used"`
	GPIOBaseOffset int           `json:"gpio_base_offset"`
	Output         []string      `json:"output"`
	Duration       time.Duration `json:"duration"`
}

// DefaultOptions returns recommended options for Raspberry Pi MMDVM hats
// (including the LoneStar Dual MMDVM Hat on /dev/ttyAMA0 with GPIO 20/21).
func DefaultOptions() Options {
	return Options{
		Port:             DefaultPort,
		Baud:             DefaultBaud,
		Boot0Pin:         DefaultBoot0Pin,
		ResetPin:         DefaultResetPin,
		AutoSwapPolarity: true,
		Verify:           true,
	}
}

// CheckAvailable locates the stm32flash binary using path if provided, or via
// PATH lookup when path is empty. It returns the resolved binary path and true
// if found and executable.
func CheckAvailable(path string) (string, bool) {
	if path != "" {
		if info, err := os.Stat(path); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return path, true
		}
		if resolved, err := exec.LookPath(path); err == nil {
			return resolved, true
		}
		return "", false
	}
	resolved, err := exec.LookPath("stm32flash")
	if err != nil {
		return "", false
	}
	return resolved, true
}

// Flash validates imageBytes (.bin or .hex), writes them to a secure temporary
// file, and invokes stm32flash (or the configured Runner / Mock simulator) to
// flash and verify the STM32 modem firmware.
func Flash(ctx context.Context, imageBytes []byte, opts Options) (*Result, error) {
	start := time.Now()
	if ctx == nil {
		ctx = context.Background()
	}

	// Fill standard defaults for unset fields.
	if opts.Port == "" {
		opts.Port = DefaultPort
	}
	if opts.Baud == 0 {
		opts.Baud = DefaultBaud
	}
	if opts.Boot0Pin == 0 && opts.ResetPin == 0 {
		opts.Boot0Pin = DefaultBoot0Pin
		opts.ResetPin = DefaultResetPin
	}

	emit := func(p Progress) {
		if opts.OnProgress != nil {
			opts.OnProgress(p)
		}
	}
	fail := func(state *parseState, err error) (*Result, error) {
		p := Progress{
			Stage:   "error",
			Message: err.Error(),
			Error:   err.Error(),
		}
		if state != nil {
			p.ChipID = state.chipID
			p.ChipName = state.chipName
			p.BootloaderVer = state.bootloaderVer
			p.BytesWritten = state.bytesWritten
			p.TotalBytes = state.totalBytes
		}
		emit(p)
		return nil, err
	}

	// 1. Parse and validate firmware image (.hex or .bin).
	baseAddr, bin, format, err := ParseFirmware(imageBytes)
	if err != nil {
		return fail(nil, fmt.Errorf("invalid firmware image: %w", err))
	}
	if !opts.SkipVectorCheck {
		if err := ValidateVectorTable(baseAddr, bin); err != nil {
			return fail(nil, fmt.Errorf("firmware vector table check failed: %w", err))
		}
	}

	totalBytes := len(bin)

	// 2. Select runner and resolve stm32flash binary path.
	runner := opts.Runner
	binPath := opts.STM32FlashPath
	if runner == nil {
		if opts.Mock {
			runner = NewMockRunner()
			if binPath == "" {
				binPath = "stm32flash"
			}
		} else {
			resolved, ok := CheckAvailable(opts.STM32FlashPath)
			if !ok {
				if opts.STM32FlashPath != "" {
					return fail(nil, fmt.Errorf("stm32flash binary not found or not executable at %q", opts.STM32FlashPath))
				}
				return fail(nil, errors.New("stm32flash binary not found in PATH; install stm32flash or set Options.STM32FlashPath"))
			}
			binPath = resolved
			runner = ExecRunner{}
		}
	} else if binPath == "" {
		binPath = "stm32flash"
	}

	// 3. Write uploaded bytes to a secure temp file with matching extension (.bin or .hex).
	tmpFile, err := os.CreateTemp("", "monsdvm-fw-*."+format)
	if err != nil {
		return fail(nil, fmt.Errorf("create temp firmware file: %w", err))
	}
	tmpPath := tmpFile.Name()
	defer os.Remove(tmpPath)

	if err := tmpFile.Chmod(0o600); err != nil {
		_ = tmpFile.Close()
		return fail(nil, fmt.Errorf("chmod temp firmware file: %w", err))
	}
	if _, err := tmpFile.Write(imageBytes); err != nil {
		_ = tmpFile.Close()
		return fail(nil, fmt.Errorf("write temp firmware file: %w", err))
	}
	if err := tmpFile.Close(); err != nil {
		return fail(nil, fmt.Errorf("close temp firmware file: %w", err))
	}

	// 4. Detect Linux gpiochip base offset (0 on older kernels/macOS, e.g. 512 on Pi kernel 6.6+).
	gpioBase := 0
	if opts.GPIOBaseOffset != nil {
		gpioBase = *opts.GPIOBaseOffset
	} else if !opts.DisableGPIO && !opts.Mock && opts.Runner == nil {
		gpioBase = DetectGPIOBase(defaultSysfsGPIODir)
	}

	boot0 := opts.Boot0Pin
	reset := opts.ResetPin
	swapped := false

	state := &parseState{
		baseAddr:   baseAddr,
		totalBytes: totalBytes,
		verify:     opts.Verify,
	}

	var allOutput []string

	// 5. Optional best-effort write-unprotect (`stm32flash -k`).
	if opts.Unlock {
		emit(Progress{
			Stage:      "entering_bootloader",
			Percent:    4,
			Message:    "Attempting best-effort flash write-unprotect (-k)",
			TotalBytes: totalBytes,
		})
		unlockArgs := buildUnlockArgs(opts, boot0, reset, gpioBase)
		_ = runner.Run(ctx, binPath, unlockArgs, func(line string) {
			allOutput = append(allOutput, line)
		})
	}

	// 6. Flash attempt helper.
	runAttempt := func(b0, rst int, msg string) error {
		state.lastErrorLine = ""
		state.bytesWritten = 0

		emit(Progress{
			Stage:      "entering_bootloader",
			Percent:    5,
			Message:    msg,
			TotalBytes: totalBytes,
		})

		args := buildFlashArgs(opts, tmpPath, b0, rst, gpioBase)
		err := runner.Run(ctx, binPath, args, func(line string) {
			allOutput = append(allOutput, line)
			if prog := state.parseLine(line); prog != nil {
				emit(*prog)
			}
		})
		return err
	}

	firstMsg := fmt.Sprintf("Entering STM32 bootloader on %s (GPIO BOOT0=%d, NRST=%d)", opts.Port, boot0, reset)
	if opts.DisableGPIO {
		firstMsg = fmt.Sprintf("Entering STM32 bootloader on %s", opts.Port)
	}

	runErr := runAttempt(boot0, reset, firstMsg)

	// 7. Automatic swapped-polarity retry (some vendor dual hats swap BOOT0 & NRST).
	if runErr != nil && opts.AutoSwapPolarity && !opts.DisableGPIO && boot0 != reset && ctx.Err() == nil {
		boot0, reset = reset, boot0
		swapped = true
		retryMsg := fmt.Sprintf("Retrying with swapped GPIO polarity on %s (BOOT0=%d, NRST=%d)", opts.Port, boot0, reset)
		runErr = runAttempt(boot0, reset, retryMsg)
	}

	if runErr != nil {
		if ctx.Err() != nil {
			return fail(state, fmt.Errorf("flash canceled: %w", ctx.Err()))
		}
		if state.lastErrorLine != "" {
			return fail(state, fmt.Errorf("stm32flash failed (%s): %w", state.lastErrorLine, runErr))
		}
		return fail(state, fmt.Errorf("stm32flash failed: %w", runErr))
	}

	bytesWritten := state.bytesWritten
	if bytesWritten == 0 {
		bytesWritten = totalBytes
	}

	chipName := state.chipName
	if chipName == "" && state.chipID != 0 {
		chipName = ChipName(state.chipID)
	}

	emit(Progress{
		Stage:         "done",
		Percent:       100,
		Message:       "Firmware flash completed successfully",
		ChipID:        state.chipID,
		ChipName:      chipName,
		BootloaderVer: state.bootloaderVer,
		BytesWritten:  bytesWritten,
		TotalBytes:    totalBytes,
	})

	return &Result{
		BinaryPath:     binPath,
		BaseAddr:       baseAddr,
		Format:         format,
		ChipID:         state.chipID,
		ChipName:       chipName,
		BootloaderVer:  state.bootloaderVer,
		BytesWritten:   bytesWritten,
		Verified:       opts.Verify,
		SwappedPins:    swapped,
		Boot0PinUsed:   boot0,
		ResetPinUsed:   reset,
		GPIOBaseOffset: gpioBase,
		Output:         allOutput,
		Duration:       time.Since(start),
	}, nil
}

func buildFlashArgs(opts Options, tmpPath string, boot0, reset, gpioBase int) []string {
	var args []string
	if opts.Baud > 0 {
		args = append(args, "-b", strconv.Itoa(opts.Baud))
	}
	if opts.Verify {
		args = append(args, "-v")
	}
	args = append(args, "-w", tmpPath, "-g", "0x0", "-R")
	if !opts.DisableGPIO {
		args = append(args, "-i", FormatGPIOSequence(boot0, reset, gpioBase))
	}
	args = append(args, opts.Port)
	return args
}

func buildUnlockArgs(opts Options, boot0, reset, gpioBase int) []string {
	var args []string
	if opts.Baud > 0 {
		args = append(args, "-b", strconv.Itoa(opts.Baud))
	}
	args = append(args, "-k")
	if !opts.DisableGPIO {
		args = append(args, "-i", FormatGPIOSequence(boot0, reset, gpioBase))
	}
	args = append(args, opts.Port)
	return args
}
