//go:build !linux && !windows

package childproc

import (
	"os"
	"syscall"
)

// SysProcAttr is empty where there is no parent-death signal (macOS); an
// engine left by a crash is replaced on the next start instead.
func SysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{}
}

// Tie does nothing here: macOS has no way to end a child with
// its parent.
func Tie(*os.Process) {}
