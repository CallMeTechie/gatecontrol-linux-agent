package setup

import (
	"strings"
	"unicode"
)

// ValidName: the names GateControl takes (services/linuxPairing.js, cleanText): 1 to 60 letters, digits and the few signs names
// have, nothing invisible, no pile of accents. Checked here first, so that it is said in the first step and not by GateControl later.
func ValidName(s string) bool {
	n, marks, real := 0, 0, false
	for _, r := range s {
		n++
		switch {
		case unicode.In(r, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector):
			return false
		case unicode.IsMark(r):
			if marks++; marks > 2 || n == 1 {
				return false
			}
			continue
		case unicode.IsLetter(r), unicode.IsNumber(r):
			real = true
		case !strings.ContainsRune(" ._-()+&#@/:,’'", r):
			return false
		}
		marks = 0
	}
	return n <= 60 && real
}

// cleanName: one blank where there are more, none at the ends.
func cleanName(s string) string {
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool { return r == ' ' }), " ")
}

// SystemName with only such characters.
func SystemName(s string) string {
	s = cleanName(strings.Map(func(r rune) rune {
		if ValidName("a" + string(r)) {
			return r
		}
		return -1
	}, s))
	if r := []rune(s); len(r) > 60 {
		s = strings.TrimSpace(string(r[:60]))
	}
	return s
}
