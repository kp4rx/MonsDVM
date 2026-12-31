package hostname

import "syscall"

func setKernel(name string) error { return syscall.Sethostname([]byte(name)) }
