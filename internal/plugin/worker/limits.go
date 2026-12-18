package worker

import (
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"time"

	"golang.org/x/sys/unix"
)

const memoryLimit = 256 << 20

func setLimits() error {
	runtime.GOMAXPROCS(2)
	debug.SetMaxThreads(32)
	debug.SetMemoryLimit(memoryLimit / 2)
	for resource, limit := range map[int]uint64{
		unix.RLIMIT_CORE:   0,
		unix.RLIMIT_FSIZE:  0,
		unix.RLIMIT_NOFILE: 32,
		unix.RLIMIT_CPU:    30,
	} {
		if err := restrict(resource, limit); err != nil {
			return err
		}
	}
	return platformLimits()
}

func restrict(resource int, limit uint64) error {
	var current unix.Rlimit
	if err := unix.Getrlimit(resource, &current); err != nil {
		return err
	}
	limit = min(limit, current.Cur)
	if err := unix.Setrlimit(resource, &unix.Rlimit{Cur: limit, Max: limit}); err != nil {
		return fmt.Errorf("setrlimit(%d): %w", resource, err)
	}
	return nil
}

// The Go heap limit is a collection target. Check peak resident memory too,
// since macOS does not enforce RLIMIT_RSS and Linux only limits writable data.
func watchMemory(rssUnit int64) {
	for {
		var usage unix.Rusage
		if unix.Getrusage(unix.RUSAGE_SELF, &usage) != nil || usage.Maxrss > memoryLimit/rssUnit {
			os.Exit(2)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
