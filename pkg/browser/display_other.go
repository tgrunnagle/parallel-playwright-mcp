//go:build !linux

package browser

import "syscall"

// displaySysProcAttr returns nil: virtual displays are started only on
// Linux.
func displaySysProcAttr() *syscall.SysProcAttr {
	return nil
}
