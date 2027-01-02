// Package rootpart splits MonsDVM into two processes of the same program file:
//
//   - The root part starts first and stays small. It does only what needs root rights:
//     open device files, save to the SD card, change the Wi-Fi, flash the modem,
//     install signed updates of the program and the system, change the host name, turn the Pi off.
//   - The worker is everything else: radio, networks, web interface, displays. It runs
//     as the user UID, may additionally use ports below 1024 and nothing more.
//
// They talk through a socket pair that nobody else can reach. The root part does not
// trust the worker: every request is checked here, and nothing that the worker sends
// becomes a command, a path or a program name. When one of them ends, both end, and
// the supervisor of the service starts them again.
package rootpart

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"monsdvm/internal/flasher"
	"monsdvm/internal/model"
	"monsdvm/internal/release"
	"monsdvm/internal/system"
	"monsdvm/internal/wifi"
)

const (
	// UID and GID of the worker. There is no entry in /etc/passwd, so that a software
	// update alone can introduce it.
	UID = 8610
	GID = 8610

	workerEnv  = "MONSDVM_WORKER"
	workerFD   = 3
	maxMessage = 128 << 10
	maxImage   = 4 << 20 // modem firmware
	maxJobs    = 16
)

// The jobs of the root part. This is the complete list.
const (
	opDevice   = "device"   // open a serial port, I2C bus or graphics device
	opCommit   = "commit"   // save the files in RAM to the SD card
	opData     = "data"     // replace a list on the SD card
	opPower    = "power"    // reboot or shutdown
	opFlash    = "flash"    // write modem firmware
	opWiFi     = "wifi"     // methods of wifi.Control
	opUpdate   = "update"   // methods of update.Root
	opHostname = "hostname" // change the name of the hotspot, see internal/hostname
	opSystem   = "system"   // methods of update.SystemRoot
	opRestart  = "restart"  // end the worker and start the program that is in place now
)

type request struct {
	ID   uint64          `json:"id"`
	Op   string          `json:"op"`
	Args json.RawMessage `json:"args,omitempty"`
}

type reply struct {
	ID     uint64          `json:"id"`
	Error  string          `json:"error,omitempty"`
	Kind   int             `json:"kind,omitempty"` // of the error: 1 + index in kinds
	Errno  uint32          `json:"errno,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
}

// kinds are the errors that callers ask for with errors.Is.
var kinds = []error{wifi.ErrInvalidSSID, wifi.ErrInvalidPSK, wifi.ErrInvalidCountry, wifi.ErrNetworkNotFound}

type deviceArgs struct {
	Path     string `json:"path"`
	NonBlock bool   `json:"non_block,omitempty"`
}

type flashArgs struct {
	Tool             string `json:"tool,omitempty"`
	Port             string `json:"port"`
	Baud             int    `json:"baud"`
	Boot0Pin         int    `json:"boot0_pin"`
	ResetPin         int    `json:"reset_pin"`
	DisableGPIO      bool   `json:"disable_gpio,omitempty"`
	AutoSwapPolarity bool   `json:"auto_swap_polarity,omitempty"`
	Verify           bool   `json:"verify,omitempty"`
	Unlock           bool   `json:"unlock,omitempty"`
	SkipVectorCheck  bool   `json:"skip_vector_check,omitempty"`
}

type wifiArgs struct {
	Interface string                  `json:"interface"`
	Do        string                  `json:"do"`
	Timeout   time.Duration           `json:"timeout,omitempty"`
	Text      string                  `json:"text,omitempty"` // SSID or country
	Network   *wifi.AddNetworkRequest `json:"network,omitempty"`
	AP        *wifi.APConfig          `json:"ap,omitempty"`
}

type updateArgs struct {
	Do      string          `json:"do"`
	Modem   bool            `json:"modem,omitempty"`
	Reason  string          `json:"reason,omitempty"`
	Release *release.Signed `json:"release,omitempty"`
}

type systemArgs struct {
	Do      string          `json:"do"`
	Part    string          `json:"part,omitempty"`
	Had     system.Had      `json:"had"`
	Release *release.Signed `json:"release,omitempty"`
}

type updateReply struct {
	Trial bool                `json:"trial,omitempty"`
	Modem bool                `json:"modem,omitempty"`
	Offer *release.Signed     `json:"offer,omitempty"`
	Last  *model.UpdateResult `json:"last,omitempty"`
}

var (
	devicePattern = regexp.MustCompile(`^/dev/(tty(AMA|S|SC|ACM|USB)[0-9]{1,3}|i2c-[0-9]{1,3}|dri/card[0-9]{1,2})$`)
	serialPattern = regexp.MustCompile(`^/dev/tty(AMA|S|SC|ACM|USB)[0-9]{1,3}$`)
	wlanPattern   = regexp.MustCompile(`^wl[a-z0-9]{1,13}$`)
)

// checkDevice returns the real path of a device that the worker may have. Names like
// /dev/serial0 are links to it; only root can make links in /dev.
func checkDevice(path string, allowed *regexp.Regexp) (string, error) {
	if !strings.HasPrefix(path, "/dev/") || filepath.Clean(path) != path {
		return "", fmt.Errorf("%q is not a device for MonsDVM", path)
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		var pe *os.PathError
		if errors.As(err, &pe) {
			err = pe.Err // callers name the device themselves
		}
		return "", err
	}
	if !allowed.MatchString(real) {
		return "", fmt.Errorf("%q is not a device for MonsDVM", path)
	}
	fi, err := os.Lstat(real)
	if err != nil {
		return "", err
	}
	if fi.Mode()&os.ModeCharDevice == 0 {
		return "", fmt.Errorf("%q is not a device", path)
	}
	return real, nil
}

// flashOptions checks what the worker asks for.
func (a flashArgs) options() (flasher.Options, error) {
	o := flasher.DefaultOptions()
	port, err := checkDevice(a.Port, serialPattern)
	switch {
	case err != nil:
		return o, err
	case a.Baud < 1200 || a.Baud > 1_000_000:
		return o, fmt.Errorf("%d is not a usable baud rate", a.Baud)
	case a.Boot0Pin < 0 || a.Boot0Pin > 53 || a.ResetPin < 0 || a.ResetPin > 53:
		return o, errors.New("a GPIO pin must be between 0 and 53")
	}
	tool, ok := flasher.CheckAvailable("")
	if a.Tool != "" && a.Tool != tool {
		return o, fmt.Errorf("flasher.stm32flash_path: only the stm32flash of the system (%s) can be used", tool)
	}
	if !ok {
		return o, errors.New("stm32flash is not installed")
	}
	o.STM32FlashPath, o.Port, o.Baud, o.Boot0Pin, o.ResetPin = tool, port, a.Baud, a.Boot0Pin, a.ResetPin
	o.DisableGPIO, o.AutoSwapPolarity, o.Verify, o.Unlock, o.SkipVectorCheck = a.DisableGPIO, a.AutoSwapPolarity, a.Verify, a.Unlock, a.SkipVectorCheck
	return o, nil
}
