package lua

import (
	"syscall"

	"golang.org/x/sys/unix"
)

func execGroupEmpty(pgid int) bool {
	const zombie = 5 // SZOMB in sys/proc.h
	members, err := unix.SysctlKinfoProcSlice("kern.proc.pgrp", pgid)
	if err != nil {
		return false
	}
	for _, member := range members {
		if member.Proc.P_stat != zombie {
			return false
		}
	}
	return true
}

func awaitExecExit(pid int) error {
	syscall.ForkLock.RLock()
	queue, err := syscall.Kqueue()
	if err == nil {
		syscall.CloseOnExec(queue)
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return err
	}
	defer syscall.Close(queue)
	watch := []syscall.Kevent_t{{Ident: uint64(pid), Filter: syscall.EVFILT_PROC, Flags: syscall.EV_ADD | syscall.EV_ONESHOT, Fflags: syscall.NOTE_EXIT}}
	_, err = syscall.Kevent(queue, watch, nil, nil)
	if err == syscall.ESRCH {
		// The child exited before the watch was installed, but we have not reaped it.
		return nil
	}
	if err != nil {
		return err
	}
	var events [1]syscall.Kevent_t
	for {
		_, err := syscall.Kevent(queue, nil, events[:], nil)
		if err != syscall.EINTR {
			return err
		}
	}
}
