package terminal

import "golang.org/x/sys/unix"

// dropInput discards what was typed and not read.
func dropInput(fd int) { unix.IoctlSetInt(fd, unix.TCFLSH, unix.TCIFLUSH) }
