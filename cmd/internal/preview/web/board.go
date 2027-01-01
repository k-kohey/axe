package web

import (
	"cmp"
	"maps"
	"slices"
	"sync"
)

// topic is what a message is about. A newer message about the same topic replaces an older one.
type topic struct{ streamID, kind string }

// cardsTopic is about which streams there are. A page needs it before anything about a stream.
var cardsTopic = topic{kind: "cards"}

type message struct {
	topic
	seq  int    // grows with every message
	data string // JSON in a single line
}

// board holds the last message about each topic. So a page that opens later sees what the others see,
// and one that is slow skips frames instead of falling behind.
type board struct {
	mu      sync.Mutex
	latest  map[topic]message
	lastSeq int
	changed chan struct{} // closed by the next message
}

func newBoard() *board {
	return &board{latest: make(map[topic]message), changed: make(chan struct{})}
}

func (b *board) post(t topic, data string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lastSeq++
	b.latest[t] = message{t, b.lastSeq, data}
	close(b.changed)
	b.changed = make(chan struct{})
}

// forget removes all messages about a stream.
func (b *board) forget(streamID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	maps.DeleteFunc(b.latest, func(t topic, _ message) bool { return t.streamID == streamID })
}

// since returns the messages after the one with the number seq, the number of the last message, and a
// channel that is closed when there are more.
func (b *board) since(seq int) (messages []message, last int, changed <-chan struct{}) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, m := range b.latest {
		if m.seq > seq {
			messages = append(messages, m)
		}
	}
	order := func(m message) int {
		if m.topic == cardsTopic {
			return 0
		}
		return m.seq
	}
	slices.SortFunc(messages, func(a, b message) int { return cmp.Compare(order(a), order(b)) })
	return messages, b.lastSeq, b.changed
}
