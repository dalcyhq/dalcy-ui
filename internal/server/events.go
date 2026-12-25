package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
)

// Publish sets the session's latest event of this name, with data as JSON, and wakes every event stream. Each event
// name carries a whole state: a stream that falls behind skips older events of a name and still gets the latest one,
// and a stream that opens later starts with the latest event of every name. A stream writes only the names published
// since its last write.
func (s *Session) Publish(name string, data any) error {
	b, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("server: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.latest[name]; !ok {
		s.names = append(s.names, name)
	}
	s.latest[name] = fmt.Appendf(nil, "event: %s\ndata: %s\n\n", name, b)
	s.vers[name]++
	for wake := range s.subs {
		select {
		case wake <- struct{}{}:
		default: // already woken; it will read the latest events
		}
	}
	return nil
}

// Streams counts the session's open event streams whose page query names page.
func (s *Session) Streams(page string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, p := range s.subs {
		if p == page {
			n++
		}
	}
	return n
}

// serveEvents streams the session's events as Server-Sent Events until the request, the session or the server ends.
// The last event tells the page whether its session ended or the active project changed.
func (s *Session) serveEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	wake, sent := make(chan struct{}, 1), map[string]int{}
	wake <- struct{}{}
	s.mu.Lock()
	s.subs[wake] = r.URL.Query().Get("page")
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.subs, wake); s.mu.Unlock() }()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(": open\n\n"))
	flusher.Flush()
	for {
		select {
		case <-r.Context().Done():
		case <-s.ctx.Done():
		case <-wake:
			s.mu.Lock()
			var out []byte
			for _, name := range s.names {
				if sent[name] != s.vers[name] {
					out, sent[name] = append(out, s.latest[name]...), s.vers[name]
				}
			}
			s.mu.Unlock()
			if _, err := w.Write(out); err != nil {
				return
			}
			flusher.Flush()
			continue
		}
		// A stopping server ends base first, then the request and s.ctx in either order, so s.ctx can still be live here.
		// When neither has ended, the client left.
		if s.ctx.Err() != nil || s.base.Err() != nil {
			if created, ok := context.Cause(s.ctx).(projectChange); ok {
				_, _ = fmt.Fprintf(w, "event: project-changed\ndata: %t\n\n", created)
			} else {
				_, _ = w.Write([]byte("event: ended\ndata: {}\n\n"))
			}
			flusher.Flush()
		}
		return
	}
}
