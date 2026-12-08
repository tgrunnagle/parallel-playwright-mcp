package browser

import "syscall"

// displaySysProcAttr has the kernel send an Xvfb SIGTERM when the server
// dies, even by SIGKILL or the OOM killer, so a killed server leaves no
// display running. The signal follows the OS thread that started Xvfb; the
// Go runtime does not end its threads while the process runs, so in
// practice that is the server's exit.
func displaySysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
}
