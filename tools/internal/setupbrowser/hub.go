package setupbrowser

import "sync"

// hub fans events out to the open streams. A slow stream loses frames,
// never states: the newest state replaces what it has not read yet.
type hub struct {
	mu     sync.Mutex
	next   int
	subs   map[int]*sub
	last   *Event // the newest frame, for a stream that just opened
	closed bool
}

type sub struct {
	ch chan Event
}

func newHub() *hub { return &hub{subs: map[int]*sub{}} }

func (h *hub) subscribe(first Event) (<-chan Event, func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	s := &sub{ch: make(chan Event, 8)}
	if h.closed {
		s.ch <- first
		close(s.ch)
		return s.ch, func() {}
	}
	id := h.next
	h.next++
	h.subs[id] = s
	s.ch <- first
	if h.last != nil {
		s.ch <- *h.last
	}
	return s.ch, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if _, ok := h.subs[id]; ok {
			delete(h.subs, id)
			close(s.ch)
		}
	}
}

func (h *hub) publish(ev Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	if ev.Type == "frame" {
		e := ev
		h.last = &e
	}
	for _, s := range h.subs {
		select {
		case s.ch <- ev:
			continue
		default:
		}
		if ev.Type == "frame" {
			continue // drop it: the next frame is on its way
		}
		// Make room for a state: drop the oldest queued event.
		select {
		case <-s.ch:
		default:
		}
		select {
		case s.ch <- ev:
		default:
		}
	}
}

func (h *hub) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs)
}

func (h *hub) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	h.closed = true
	for id, s := range h.subs {
		close(s.ch)
		delete(h.subs, id)
	}
	h.last = nil
}
