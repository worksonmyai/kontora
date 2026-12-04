//go:build darwin || linux

package pluginsdk

import (
	"os"
	"syscall"
)

func redirectStdout() (*os.File, error) {
	// Close the private descriptor on exec so children cannot write protocol frames.
	fd, _, errno := syscall.Syscall(syscall.SYS_FCNTL, 1, syscall.F_DUPFD_CLOEXEC, 3)
	if errno != 0 {
		return nil, os.NewSyscallError("dup stdout", errno)
	}
	out := os.NewFile(fd, "plugin protocol stdout")
	if err := stderrToStdout(); err != nil {
		_ = out.Close()
		return nil, os.NewSyscallError("redirect stdout to stderr", err)
	}
	return out, nil
}
