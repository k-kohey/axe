package simdevice

import (
	"bytes"
	"iter"
)

// lineSplitter finds the lines in the output of a program, which arrives in pieces.
type lineSplitter struct{ partial []byte }

// split returns the lines that data completes, trimmed and without empty ones.
func (s *lineSplitter) split(data []byte) iter.Seq[string] {
	s.partial = append(s.partial, data...)
	return func(yield func(string) bool) {
		for {
			line, rest, complete := bytes.Cut(s.partial, []byte("\n"))
			if !complete {
				return
			}
			s.partial = rest
			if line = bytes.TrimSpace(line); len(line) > 0 && !yield(string(line)) {
				return
			}
		}
	}
}
