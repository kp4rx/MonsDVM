package system

import (
	"bytes"
	"fmt"
	"os"
	"syscall"
	"time"
	"unsafe"

	"monsdvm/internal/persist"
)

// Open returns the SD card of this hotspot, or an error that tells why its system cannot
// be updated.
func Open(app string) (*Card, error) {
	st := persist.Detect()
	if st.Mode != persist.ModeAlpineDisklessRO || st.MountPoint != "/media/mmcblk0p1" {
		return nil, fmt.Errorf("the system is only updated on cards made from the MonsDVM image")
	}
	model, _ := os.ReadFile("/proc/device-tree/model")
	if !bytes.HasPrefix(model, []byte("Raspberry Pi Zero W")) {
		return nil, fmt.Errorf("the system is only updated on the Raspberry Pi Zero W")
	}
	line, err := os.ReadFile("/proc/cmdline")
	if err != nil {
		return nil, err
	}
	flag, _ := os.ReadFile("/proc/device-tree/chosen/bootloader/tryboot")
	return &Card{Dir: st.MountPoint, App: app, Cmdline: string(line), Trial: bytes.Equal(flag, []byte{0, 0, 0, 1}),
		OnCard: persist.OnCard, Free: free, Reboot: tryboot, Breathe: func() { time.Sleep(4 * time.Millisecond) }}, nil
}

func free(dir string) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return int64(st.Bavail) * int64(st.Bsize), nil
}

// tryboot restarts the Pi and asks the firmware for tryboot.txt, once. The reboot command
// of Alpine cannot pass that on.
func tryboot() error {
	arg, err := syscall.BytePtrFromString("0 tryboot")
	if err != nil {
		return err
	}
	return persist.Exclusive(func() error {
		syscall.Sync()
		_, _, no := syscall.Syscall6(syscall.SYS_REBOOT, syscall.LINUX_REBOOT_MAGIC1, syscall.LINUX_REBOOT_MAGIC2,
			syscall.LINUX_REBOOT_CMD_RESTART2, uintptr(unsafe.Pointer(arg)), 0, 0)
		return no
	})
}

// Watch keeps the Pi running for at most limit while a system is on trial. When the
// program ends, hangs or takes longer, the hardware restarts the Pi with the old system.
// stop ends that after Confirm.
func Watch(limit time.Duration) (stop func(), err error) {
	f, err := os.OpenFile("/dev/watchdog", os.O_WRONLY, 0)
	if err != nil {
		return nil, err
	}
	end := make(chan struct{})
	go func() {
		t := time.NewTicker(4 * time.Second)
		defer t.Stop()
		until := time.After(limit)
		for {
			_, _ = f.Write([]byte{0})
			select {
			case <-t.C:
			case <-until:
				<-end // no more signs of life
				return
			case <-end:
				_, _ = f.Write([]byte("V")) // turns it off
				f.Close()
				return
			}
		}
	}()
	return func() { close(end) }, nil
}
