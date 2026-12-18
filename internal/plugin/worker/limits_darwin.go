package worker

import "golang.org/x/sys/unix"

func platformLimits() error {
	if err := restrict(unix.RLIMIT_NPROC, 0); err != nil {
		return err
	}
	go watchMemory(1)
	return nil
}
