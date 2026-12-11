//go:build !windows

package ctl

import (
	"errors"
	"syscall"
)

// processAlive reports whether pid still exists (kill -0).
func processAlive(pid int) (bool, error) {
	err := syscall.Kill(pid, 0)
	return !errors.Is(err, syscall.ESRCH), err
}
