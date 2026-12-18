package worker

import (
	"bytes"
	"errors"
	"io"
	"os"
	"runtime"
	"strconv"
	"unsafe"

	"golang.org/x/sys/unix"
)

func platformLimits() error {
	// The Go runtime reserves more address space than it uses. Limit writable
	// mappings rather than the whole address space. The race detector maps its
	// shadow memory as writable data at startup, far above this limit.
	if !raceEnabled {
		if err := restrict(unix.RLIMIT_DATA, memoryLimit); err != nil {
			return err
		}
	}
	if err := denySubprocesses(); err != nil {
		return err
	}
	status, err := os.Open("/proc/self/status")
	if err != nil {
		return err
	}
	if _, err := peakRSS(status); err != nil {
		return err
	}
	go watchMemory(func() (int64, error) { return peakRSS(status) })
	return nil
}

// Linux keeps ru_maxrss across execve, so getrusage would report the peak of
// the parent that started the worker. VmHWM counts only the worker's memory.
func peakRSS(status *os.File) (int64, error) {
	var buf [4096]byte
	n, err := status.ReadAt(buf[:], 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return 0, err
	}
	for line := range bytes.Lines(buf[:n]) {
		value, ok := bytes.CutPrefix(line, []byte("VmHWM:"))
		if !ok {
			continue
		}
		if fields := bytes.Fields(value); len(fields) == 2 && string(fields[1]) == "kB" {
			kb, err := strconv.ParseInt(string(fields[0]), 10, 64)
			return kb << 10, err
		}
		break
	}
	return 0, errors.New("no VmHWM in kB in /proc/self/status")
}

// Linux counts threads against RLIMIT_NPROC. Allow the Go runtime to create
// threads but reject new processes on all current and future worker threads.
func denySubprocesses() error {
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return err
	}
	filter := []unix.SockFilter{{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS}} // seccomp_data.nr
	deny := func(number, errno uint32) {
		filter = append(filter,
			unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: number, Jf: 1},
			unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ERRNO | errno})
	}
	if runtime.GOARCH == "amd64" {
		// Linux arm64 has neither fork nor vfork.
		deny(57, uint32(unix.EPERM))
		deny(58, uint32(unix.EPERM))
	}
	deny(unix.SYS_EXECVE, uint32(unix.EPERM))
	deny(unix.SYS_EXECVEAT, uint32(unix.EPERM))
	// libc falls back to clone when clone3 is unavailable.
	deny(unix.SYS_CLONE3, uint32(unix.ENOSYS))
	filter = append(filter,
		unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: unix.SYS_CLONE, Jf: 3},
		unix.SockFilter{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 16}, // seccomp_data.args[0]
		unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JSET | unix.BPF_K, K: unix.CLONE_THREAD, Jt: 1},
		unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM)},
		unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ALLOW})
	program := unix.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]}
	tid, _, errno := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, unix.SECCOMP_FILTER_FLAG_TSYNC, uintptr(unsafe.Pointer(&program)))
	if errno != 0 {
		return errno
	}
	if tid != 0 {
		return errors.New("could not apply process limits to all worker threads")
	}
	return nil
}
