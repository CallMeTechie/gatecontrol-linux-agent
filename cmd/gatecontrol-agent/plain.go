package main

import (
	"bytes"
	"io"
	"slices"
	"sync"
	"unicode"
	"unicode/utf8"
)

// plain is the terminal (and the log) of the person. Everything the commands print goes through it, also words of GateControl and names:
// nothing of that may move the cursor, change the title of the window or turn the reading direction. Only the few styles of the
// console itself get through.
type plain struct {
	w    io.Writer
	mu   sync.Mutex // (the log writes from everywhere)
	rest []byte     // the beginning of a character
}

// what the console uses (setup_console.go)
const (
	styleBold = "\x1b[1m"
	styleOff  = "\x1b[0m"
	styleQR   = "\x1b[38;5;16;48;5;231m"
)

var styles = []string{styleBold, styleOff, styleQR}

func (p *plain) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	in := append(p.rest, b...)
	p.rest = nil
	out := make([]byte, 0, len(in))
	for len(in) > 0 {
		if in[0] == 0x1b {
			if i := slices.IndexFunc(styles, func(s string) bool { return bytes.HasPrefix(in, []byte(s)) }); i >= 0 {
				out, in = append(out, styles[i]...), in[len(styles[i]):]
				continue
			}
		}
		if !utf8.FullRune(in) {
			p.rest = append([]byte(nil), in...)
			break
		}
		r, n := utf8.DecodeRune(in)
		if visible(r, n) {
			out = append(out, in[:n]...)
		}
		in = in[n:]
	}
	if _, err := p.w.Write(out); err != nil {
		return 0, err
	}
	return len(b), nil
}

func visible(r rune, n int) bool {
	switch {
	case r == '\n', r == '\t':
		return true
	case r == utf8.RuneError && n == 1: // no character at all
		return false
	}
	return !unicode.In(r, unicode.Cc, unicode.Cf, unicode.Co, unicode.Zl, unicode.Zp)
}
