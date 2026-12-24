package main

import (
	"io"
	"os"
	"syscall"
	"unsafe"
)

// terminalColumns is the width of the terminal w writes to, 0 when it does not
// say; ok is false when w is no terminal. Tests replace it.
var terminalColumns = func(w io.Writer) (columns int, ok bool) {
	f, isFile := w.(*os.File)
	if !isFile {
		return 0, false
	}
	return windowColumns(f)
}

func isTerminal(f *os.File) bool {
	_, ok := windowColumns(f)
	return ok
}

// windowColumns asks for the size of the window, which only a terminal has: the
// mode of the file would not do, since /dev/null is a device too.
func windowColumns(f *os.File) (columns int, ok bool) {
	var size [4]uint16 // rows, columns, and both in pixels
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), syscall.TIOCGWINSZ, uintptr(unsafe.Pointer(&size)))
	return int(size[1]), errno == 0
}
