package setup

import (
	"strings"

	"rsc.io/qr"
)

// QR of a link, one line of 0 and 1 for each row, without a border. nil: it does not fit.
func QR(link string) []string {
	c, err := qr.Encode(link, qr.M)
	if err != nil {
		return nil
	}
	rows := make([]string, c.Size)
	for y := range rows {
		var b strings.Builder
		for x := range c.Size {
			if c.Black(x, y) {
				b.WriteByte('1')
			} else {
				b.WriteByte('0')
			}
		}
		rows[y] = b.String()
	}
	return rows
}
