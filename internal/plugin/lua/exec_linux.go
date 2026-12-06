package lua

import (
	"errors"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

func execGroupEmpty(pgid int) bool {
	// An orphan zombie may not be reaped by PID 1 (notably in containers).
	// Only use procfs when it describes our PID namespace and does not hide members.
	self, err := os.Readlink("/proc/self")
	if err != nil || self != strconv.Itoa(os.Getpid()) || !execProcVisible() {
		return false
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return false
	}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 {
			continue
		}
		group, err := unix.Getpgid(pid)
		if errors.Is(err, unix.ESRCH) || err == nil && group != pgid {
			continue
		}
		if err != nil {
			return false
		}
		data, err := os.ReadFile("/proc/" + entry.Name() + "/stat")
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		_, stat, ok := strings.CutLast(string(data), ") ")
		fields := strings.Fields(stat)
		if err != nil || !ok || len(fields) < 18 {
			return false
		}
		// A zombie leader can still have live threads (num_threads is field 20).
		if fields[2] == strconv.Itoa(pgid) && (fields[0] != "Z" && fields[0] != "X" || fields[17] != "1") {
			return false
		}
	}
	return true
}

func execProcVisible() bool {
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return false
	}
	visible := false
	for line := range strings.SplitSeq(string(data), "\n") {
		mount, fs, _ := strings.Cut(line, " - ")
		fields := strings.Fields(mount)
		if len(fields) < 6 || fields[4] != "/proc" {
			continue
		}
		fsFields := strings.Fields(fs)
		if len(fsFields) != 3 || fsFields[0] != "proc" || strings.Contains(fsFields[2], "hidepid=") {
			return false
		}
		visible = true
	}
	return visible
}

func awaitExecExit(pid int) error {
	var info unix.Siginfo
	for {
		err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil)
		if err != unix.EINTR {
			return err
		}
	}
}
