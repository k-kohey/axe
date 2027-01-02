package idb

import "strings"

const keyLeftShift = 225

// keyRuns lists the characters of a US keyboard by USB HID usage ID, which is what
// idb_companion expects as a keycode. IDs are consecutive within a run.
var keyRuns = []struct {
	first          uint64
	plain, shifted string
}{
	{4, "abcdefghijklmnopqrstuvwxyz", "ABCDEFGHIJKLMNOPQRSTUVWXYZ"},
	{30, "1234567890", "!@#$%^&*()"},
	{40, "\n", ""},
	{42, "\b", ""},
	{44, " ", ""},
	{45, `-=[]\`, `_+{}|`},
	{51, ";'`,./", `:"~<>?`},
}

// keyFor returns the key that types ch, and whether shift has to be held.
func keyFor(ch rune) (keycode uint64, shift, ok bool) {
	for _, run := range keyRuns {
		if i := strings.IndexRune(run.plain, ch); i >= 0 {
			return run.first + uint64(i), false, true
		}
		if i := strings.IndexRune(run.shifted, ch); i >= 0 {
			return run.first + uint64(i), true, true
		}
	}
	return 0, false, false
}
