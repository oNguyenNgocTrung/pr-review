package main

import (
	"io"
	"os"
	"syscall"
	"time"
)

// display shows progress on stderr. What cannot be written is dropped: showing
// progress never fails a Round.
type display interface {
	line(text string) // a line that stays
	life(text string) // a sign of life
	clear()           // no sign of life any more
}

// newDisplay is the display for stderr, and how often it is given a sign of
// life.
func newDisplay(stderr io.Writer) (d display, every time.Duration) {
	w := stderr
	if f, ok := stderr.(*os.File); ok {
		w = lossyFile{f}
	}
	if _, ok := terminalColumns(stderr); !ok {
		return plainLines{w}, lineEvery
	}
	return &statusLine{w: w, columns: func() int {
		n, _ := terminalColumns(stderr) // again each time: the window may be resized
		return n
	}}, statusEvery
}

// maxLifeChars is the most characters of a sign of life outside a terminal. A
// path may be longer. The lines that stay are whole: a cut path of a Transcript
// is of no use.
const maxLifeChars = 200

// plainLines writes every text as a line, for a file or a pipe.
type plainLines struct{ w io.Writer }

func (p plainLines) line(text string) { io.WriteString(p.w, text+"\n") }
func (p plainLines) life(text string) { p.line(shortened(text, maxLifeChars)) }
func (p plainLines) clear()           {}

// statusLine keeps the sign of life on one line of a terminal, which it
// rewrites and which is gone before a line that stays.
type statusLine struct {
	w       io.Writer
	columns func() int // 0: unknown
	shown   bool
}

const (
	eraseLine = "\r\x1b[K"
	// defaultColumns is the width of a terminal that does not say.
	defaultColumns = 80
)

func (s *statusLine) line(text string) {
	if s.shown {
		text = eraseLine + text
	}
	s.shown = false
	io.WriteString(s.w, text+"\n")
}

func (s *statusLine) life(text string) {
	columns := s.columns()
	if columns <= 0 {
		columns = defaultColumns
	}
	s.shown = true
	// The last column stays free: some terminals wrap as soon as it is filled.
	io.WriteString(s.w, eraseLine+cutColumns(text, columns-1))
}

func (s *statusLine) clear() {
	if s.shown {
		s.shown = false
		io.WriteString(s.w, eraseLine)
	}
}

// cutColumns is the start of s that fits n columns. Every character that may be
// wide is counted as two.
func cutColumns(s string, n int) string {
	for i, r := range s {
		if n--; r >= 0x1100 {
			n--
		}
		if n < 0 {
			return s[:i]
		}
	}
	return s
}

// lossyFile writes to the file without ending the process when nobody reads it
// any more: an os.File that is stdout or stderr raises SIGPIPE then.
type lossyFile struct{ f *os.File }

func (l lossyFile) Write(p []byte) (written int, err error) {
	conn, err := l.f.SyscallConn()
	if err != nil {
		return 0, err
	}
	waitErr := conn.Write(func(fd uintptr) bool {
		for written < len(p) {
			var n int
			n, err = syscall.Write(int(fd), p[written:])
			switch {
			case err == syscall.EINTR:
			case err == syscall.EAGAIN:
				return false // called again once the file takes more
			case err != nil:
				return true
			default:
				written += n
			}
		}
		return true
	})
	if err == nil {
		err = waitErr
	}
	return written, err
}
