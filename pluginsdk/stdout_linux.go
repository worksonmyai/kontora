package pluginsdk

import "syscall"

func stderrToStdout() error { return syscall.Dup3(2, 1, 0) }
