package childproc

import (
	"os"
	"syscall"
)

// SysProcAttr makes Linux send the engine SIGTERM if Moviestracker dies.
func SysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
}

// Tie does nothing more on Linux: Pdeathsig does it.
func Tie(*os.Process) {}
