package simdevice

import (
	"errors"
	"reflect"
	"testing"
)

func TestKeysFor(t *testing.T) {
	t.Parallel()
	got, err := keysFor("aB\n")
	want := []keyEvent{{4, 1}, {4, 0}, {225, 1}, {5, 1}, {5, 0}, {225, 0}, {40, 1}, {40, 0}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("keysFor() = %v, %v, want %v", got, err, want)
	}
	if keys, err := keysFor("aあ"); !errors.Is(err, ErrNoKey) || keys != nil {
		t.Errorf("keysFor() = %v, %v, want only ErrNoKey", keys, err)
	}
}
func TestKeyForCoversASCII(t *testing.T) {
	t.Parallel()
	type stroke struct {
		key   uint32
		shift bool
	}
	seen := map[stroke]rune{}
	for ch := ' '; ch <= '~'; ch++ {
		key, shift, ok := keyFor(ch)
		if !ok {
			t.Errorf("no key for %q", ch)
			continue
		}
		if other, dup := seen[stroke{key, shift}]; dup {
			t.Errorf("%q and %q have the same key", other, ch)
		}
		seen[stroke{key, shift}] = ch
	}
}
