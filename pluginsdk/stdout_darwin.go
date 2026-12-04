package pluginsdk

import "syscall"

func stderrToStdout() error { return syscall.Dup2(2, 1) }
