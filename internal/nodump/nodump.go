// Package nodump keeps the memory of what this process starts out of core dumps.
package nodump

import "syscall"

// Set holds for this process and all it starts from now on. Where a Linux machine
// hands core dumps to a program, it does so from a container and with a limit of 0
// too: a page of Chrome that crashes then counts as running for minutes, while
// hundreds of gigabytes of its memory are read out. Only a limit of 1 stops that.
func Set() error {
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_CORE, &limit); err != nil {
		return err
	}
	limit.Cur = 1
	return syscall.Setrlimit(syscall.RLIMIT_CORE, &limit)
}
