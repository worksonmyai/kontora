package main

import (
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"time"

	"golang.org/x/sys/unix"
)

var resourceName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

func cmdResource() {
	fs := newFlagSet("resource")
	slots := fs.Int("slots", 1, "number of concurrent commands in this pool (1 to 64)")
	timeout := fs.Duration("timeout", 15*time.Minute, "maximum queue time; 0 tries once")
	_ = fs.Parse(os.Args[2:])
	if fs.NArg() < 3 || !resourceName.MatchString(fs.Arg(0)) || fs.Arg(1) != "--" || *slots < 1 || *slots > 64 || *timeout < 0 {
		fs.Usage()
		os.Exit(2)
	}
	argv := fs.Args()[2:]
	path, err := exec.LookPath(argv[0])
	if err != nil {
		log.Fatal(err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		log.Fatal(err)
	}
	dir := filepath.Join(home, ".kontora", "resources", fs.Arg(0))
	lock, err := acquireResource(dir, *slots, *timeout)
	if err != nil {
		log.Fatal(err)
	}
	if lock == nil {
		fmt.Fprintf(os.Stderr, "resource %s: no slot available within %s\n", fs.Arg(0), *timeout)
		os.Exit(75)
	}
	// Keep the lock across exec. Signals and exit status belong to the command.
	if _, err := unix.FcntlInt(lock.Fd(), unix.F_SETFD, 0); err != nil {
		log.Fatal(err)
	}
	err = unix.Exec(path, argv, os.Environ())
	runtime.KeepAlive(lock)
	log.Fatal(err)
}

func acquireResource(dir string, slots int, timeout time.Duration) (*os.File, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(timeout)
	for {
		for i := range slots {
			path := filepath.Join(dir, fmt.Sprintf("slot-%d.lock", i))
			file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0o600)
			if err != nil {
				return nil, err
			}
			err = unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
			if err == nil {
				return file, nil
			}
			_ = file.Close()
			if !errors.Is(err, unix.EWOULDBLOCK) {
				return nil, err
			}
		}
		if remaining := time.Until(deadline); remaining > 0 {
			time.Sleep(min(remaining, 200*time.Millisecond))
		} else {
			return nil, nil
		}
	}
}
