package main

import (
	"bytes"
	"testing"
)

func TestPlain(t *testing.T) {
	for in, want := range map[string]string{
		"Büro ✓ „x“\tä\n":                           "Büro ✓ „x“\tä\n",
		"\x1b]0;TITEL\x07\x1b[2J\x1b[Hx\x9b31m\r\b": "]0;TITEL[2J[Hx31m",
		"a\u009b31m\u202eb\u200bc\u2028d\ufeff":     "a31mbcd",
		styleQR + "█" + styleOff + styleBold:        styleQR + "█" + styleOff + styleBold,
		"\x1b[31mrot":                               "[31mrot",
		"\x00\x7f":                                  "",
	} {
		var b bytes.Buffer
		p := &plain{w: &b}
		if n, err := p.Write([]byte(in)); n != len(in) || err != nil || b.String() != want {
			t.Errorf("%q: %q %d %v", in, b.String(), n, err)
		}
		// byte by byte a character still arrives whole
		if in[0] == 'B' {
			b.Reset()
			for i := range len(in) {
				_, _ = p.Write([]byte{in[i]})
			}
			if b.String() != want {
				t.Errorf("%q", b.String())
			}
		}
	}
}
