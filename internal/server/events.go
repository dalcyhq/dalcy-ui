package server

import (
	"encoding/json"
	"fmt"
	"net/http"
)

// Publish sends one named event with data as JSON to every event stream of the session. A stream that is not keeping
// up misses the event; the page reloads the full state when it reconnects.
func (s *Session) Publish(name string, data any) error {
	b, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("server: %w", err)
	}
	msg := fmt.Appendf(nil, "event: %s\ndata: %s\n\n", name, b)
	s.mu.Lock()
	defer s.mu.Unlock()
	for ch := range s.subs {
		select {
		case ch <- msg:
		default:
		}
	}
	return nil
}

// serveEvents streams the session's events as Server-Sent Events until the request, the session or the server ends.
func (s *Session) serveEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	ch := make(chan []byte, 32)
	s.mu.Lock()
	s.subs[ch] = struct{}{}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.subs, ch)
		s.mu.Unlock()
	}()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(": open\n\n"))
	flusher.Flush()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.ctx.Done():
			return
		case msg := <-ch:
			if _, err := w.Write(msg); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}
