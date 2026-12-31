//go:build !linux

package hostname

import "errors"

func setKernel(string) error { return errors.New("the name can only be changed on the hotspot") }
