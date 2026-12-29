//go:build !linux

package screen

func probe() (string, error)              { return "", errNoHardware }
func openDisplay(string) (display, error) { return nil, errNoHardware }
func lowPriority()                        {}
