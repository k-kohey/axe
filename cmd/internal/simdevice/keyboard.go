package simdevice

import (
	"errors"
	"fmt"
	"strings"
)

// ErrNoKey is what Type returns, before it types anything, if the text has other characters.
var ErrNoKey = errors.New("only the characters of a US keyboard are supported")

const keyLeftShift = 225

// keyEvent is a key and whether it goes down (1) or up (0).
type keyEvent [2]uint32

// keysFor returns the events that type text on a US keyboard.
func keysFor(text string) ([]keyEvent, error) {
	var events []keyEvent
	for _, ch := range text {
		usage, shift, ok := keyFor(ch)
		if !ok {
			return nil, fmt.Errorf("cannot type %q: %w", ch, ErrNoKey)
		}
		if shift {
			events = append(events, keyEvent{keyLeftShift, 1})
		}
		events = append(events, keyEvent{usage, 1}, keyEvent{usage, 0})
		if shift {
			events = append(events, keyEvent{keyLeftShift, 0})
		}
	}
	return events, nil
}

// keyRuns lists the characters of a US keyboard by USB HID usage ID. IDs are consecutive
// within a run.
var keyRuns = []struct {
	first          uint32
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
func keyFor(ch rune) (usage uint32, shift, ok bool) {
	for _, run := range keyRuns {
		if i := strings.IndexRune(run.plain, ch); i >= 0 {
			return run.first + uint32(i), false, true
		}
		if i := strings.IndexRune(run.shifted, ch); i >= 0 {
			return run.first + uint32(i), true, true
		}
	}
	return 0, false, false
}
