package dotbus

import (
	"fmt"
	"sync"
)

// DefaultBuffer is the per-subscriber channel capacity when config Buffer is 0.
const DefaultBuffer = 16

var errClosed = fmt.Errorf("bus closed")

type subscriberEntry struct {
	ch    chan string
	topic string
}

// Bus is a process-local multi-producer multi-consumer topic fan-out.
//
// Publish is best-effort: if a subscriber's buffer is full, that message is
// dropped for that subscriber (never blocks the publisher). Suitable for SSE
// and other live UI fan-out; not a durable queue.
type Bus struct {
	mu      sync.Mutex
	buffer  int
	topics  map[string]map[chan string]struct{}
	reverse map[<-chan string]subscriberEntry
	closed  bool
}

// New returns a Bus. buffer is the capacity of each subscriber channel;
// values less than 1 are treated as DefaultBuffer.
func New(buffer int) *Bus {
	if buffer < 1 {
		buffer = DefaultBuffer
	}
	return &Bus{
		buffer:  buffer,
		topics:  make(map[string]map[chan string]struct{}),
		reverse: make(map[<-chan string]subscriberEntry),
	}
}

// Publish sends msg to all current subscribers of topic. Slow subscribers
// (full buffer) skip the message. Returns an error if the bus is shut down or
// topic is empty.
func (b *Bus) Publish(topic, msg string) error {
	if topic == "" {
		return fmt.Errorf("bus: topic is required")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return errClosed
	}
	for ch := range b.topics[topic] {
		select {
		case ch <- msg:
		default:
			// drop for this subscriber
		}
	}
	return nil
}

// Subscribe registers a new subscriber on topic and returns its receive
// channel. The channel is closed when Unsubscribe is called or the bus is shut
// down. topic must be non-empty.
func (b *Bus) Subscribe(topic string) (<-chan string, error) {
	if topic == "" {
		return nil, fmt.Errorf("bus: topic is required")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil, errClosed
	}
	ch := make(chan string, b.buffer)
	if b.topics[topic] == nil {
		b.topics[topic] = make(map[chan string]struct{})
	}
	b.topics[topic][ch] = struct{}{}
	b.reverse[ch] = subscriberEntry{ch: ch, topic: topic}
	return ch, nil
}

// Unsubscribe removes ch from its topic and closes it. Safe to call more than
// once or after Shutdown; subsequent calls are no-ops.
func (b *Bus) Unsubscribe(ch <-chan string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.removeLocked(ch)
}

func (b *Bus) removeLocked(ch <-chan string) {
	entry, ok := b.reverse[ch]
	if !ok {
		return
	}
	delete(b.topics[entry.topic], entry.ch)
	if len(b.topics[entry.topic]) == 0 {
		delete(b.topics, entry.topic)
	}
	delete(b.reverse, ch)
	close(entry.ch)
}

// kick closes every subscriber channel and clears topic maps, but leaves the
// bus open for further Publish/Subscribe. Used on instance context cancel so
// in-flight SSE ranges end while grace-period handlers can still publish.
// No-op after Shutdown. Safe to call more than once.
func (b *Bus) kick() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	b.closeSubscribersLocked()
}

// Shutdown closes every subscriber channel and rejects further Publish/Subscribe.
// Safe to call more than once.
func (b *Bus) Shutdown() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	b.closed = true
	b.closeSubscribersLocked()
}

func (b *Bus) closeSubscribersLocked() {
	for _, entry := range b.reverse {
		close(entry.ch)
	}
	b.topics = make(map[string]map[chan string]struct{})
	b.reverse = make(map[<-chan string]subscriberEntry)
}
