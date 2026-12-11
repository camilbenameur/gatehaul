//go:build windows

package ctl

// processAlive cannot check a shell pid on Windows: the pid written by the
// job's shell is not a Windows process id, so the check is skipped.
func processAlive(pid int) (bool, error) {
	return false, nil
}
