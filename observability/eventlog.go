package observability

import (
	"fmt"
	"sync"
	"time"
)

// Event represents a task or migration event in the system.
type Event struct {
	ID        string
	Type      string
	Timestamp time.Time
	AgentID   string
	HostID    string
	Details   map[string]any
}

// EventLog is a bounded ring buffer that stores recent events.
// It is safe for concurrent use.
type EventLog struct {
	mu       sync.Mutex
	buf      []Event
	capacity int
	head     int // next write position
	count    int // number of events currently stored
	seq      uint64
}

// NewEventLog creates an EventLog with the given capacity.
func NewEventLog(capacity int) *EventLog {
	if capacity <= 0 {
		capacity = 1
	}
	return &EventLog{
		buf:      make([]Event, capacity),
		capacity: capacity,
	}
}

// Add inserts an event into the log. If ID is empty, an incrementing ID is
// auto-assigned. If Timestamp is zero, time.Now() is used. When the buffer is
// full the oldest event is overwritten.
func (el *EventLog) Add(event Event) {
	el.mu.Lock()
	defer el.mu.Unlock()

	el.seq++
	if event.ID == "" {
		event.ID = fmt.Sprintf("evt-%d", el.seq)
	}
	if event.Timestamp.IsZero() {
		event.Timestamp = time.Now()
	}

	el.buf[el.head] = event
	el.head = (el.head + 1) % el.capacity
	if el.count < el.capacity {
		el.count++
	}
}

// Recent returns up to n most recent events, newest first.
func (el *EventLog) Recent(n int) []Event {
	el.mu.Lock()
	defer el.mu.Unlock()

	if n > el.count {
		n = el.count
	}
	if n <= 0 {
		return nil
	}

	result := make([]Event, n)
	for i := 0; i < n; i++ {
		// head-1 is the most recently written, head-2 the next, etc.
		idx := (el.head - 1 - i + el.capacity) % el.capacity
		result[i] = el.buf[idx]
	}
	return result
}

// RecentByType returns up to n most recent events matching the given type,
// newest first.
func (el *EventLog) RecentByType(eventType string, n int) []Event {
	el.mu.Lock()
	defer el.mu.Unlock()

	if n <= 0 {
		return nil
	}

	result := make([]Event, 0, n)
	for i := 0; i < el.count && len(result) < n; i++ {
		idx := (el.head - 1 - i + el.capacity) % el.capacity
		if el.buf[idx].Type == eventType {
			result = append(result, el.buf[idx])
		}
	}
	return result
}
