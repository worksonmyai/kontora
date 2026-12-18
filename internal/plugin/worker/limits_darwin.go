package worker

import "golang.org/x/sys/unix"

func platformLimits() error {
	if err := restrict(unix.RLIMIT_NPROC, 0); err != nil {
		return err
	}
	go watchMemory(func() (int64, error) {
		var usage unix.Rusage
		err := unix.Getrusage(unix.RUSAGE_SELF, &usage)
		return usage.Maxrss, err // bytes on macOS
	})
	return nil
}
