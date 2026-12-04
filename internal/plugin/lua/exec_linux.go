package lua

import "golang.org/x/sys/unix"

func execGroupEmpty(int) bool { return false }

func awaitExecExit(pid int) error {
	var info unix.Siginfo
	for {
		err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil)
		if err != unix.EINTR {
			return err
		}
	}
}
