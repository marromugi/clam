package terminal

import "golang.org/x/sys/unix"

// dropInput discards what was typed and not read.
func dropInput(fd int) { unix.IoctlSetPointerInt(fd, unix.TIOCFLUSH, 1) } // FREAD
