package main

import (
	"context"
	"io"
	"os"
	"time"
)

// The service log lives in RAM (/var/log is tmpfs), so it must not grow forever.
const maxLogBytes = 2 << 20

// limitLog keeps f below about max bytes when it is a regular file.
func limitLog(ctx context.Context, f *os.File, max int64) {
	tick := time.NewTicker(10 * time.Minute)
	defer tick.Stop()
	for {
		rotateLog(f, max)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// rotateLog copies an oversized log to <name>.1 and empties it. The service
// manager holds the file open for appending, so it cannot simply be renamed.
func rotateLog(f *os.File, max int64) {
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() <= max {
		return
	}
	if name, err := os.Readlink("/proc/self/fd/2"); err == nil {
		copyFile(name, name+".1")
	}
	_ = f.Truncate(0)
}

func copyFile(from, to string) {
	in, err := os.Open(from)
	if err != nil {
		return
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
	if err != nil {
		return
	}
	defer out.Close()
	_, _ = io.Copy(out, in)
}
