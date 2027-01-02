package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"
)

type notification struct {
	seq        int64
	kind       string
	SessionKey string `json:"sessionKey,omitempty"`
	CallKey    string `json:"callKey,omitempty"`
}

// Drain and close the bounded query before writing to a slow client. Retention
// may advance between subscribe and QueryContext, so also check for gaps.
func (s *sessionReader) replay(ctx context.Context, after, high int64) ([]notification, error) {
	if after == high {
		return nil, nil
	}
	reset := []notification{{seq: high, kind: "reset"}}
	if after > high || high-after > retainedEvents {
		return reset, nil
	}
	rows, err := s.index.db.QueryContext(ctx, `SELECT seq,kind,coalesce(session_key,''),coalesce(call_key,'')
 FROM notifications WHERE seq>? AND seq<=? ORDER BY seq`, after, high)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var batch []notification
	for rows.Next() {
		var n notification
		if err := rows.Scan(&n.seq, &n.kind, &n.SessionKey, &n.CallKey); err != nil {
			return nil, err
		}
		if n.seq != after+1 {
			return reset, nil
		}
		after = n.seq
		batch = append(batch, n)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if after != high {
		return reset, nil
	}
	return batch, nil
}

func (s *sessionReader) serveEvents(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	select {
	case <-ctx.Done():
		return
	case <-s.index.done:
	}
	if s.index.err != nil {
		http.Error(w, "index unavailable", 503)
		return
	}
	high, wake := s.subscribe()
	after := high
	// The browser keeps the original URL on automatic reconnection.
	cursor := r.Header.Get("Last-Event-ID")
	if cursor == "" {
		cursor = r.URL.Query().Get("after")
	}
	if cursor != "" {
		n, err := strconv.ParseInt(cursor, 10, 64)
		if err != nil || n < 0 {
			http.Error(w, "invalid event cursor", 400)
			return
		}
		after = n
	}
	w.Header().Set("Content-Type", "text/event-stream")
	if r.Method == http.MethodHead {
		return
	}
	control := http.NewResponseController(w)
	send := func(frame string) bool {
		_ = control.SetWriteDeadline(time.Now().Add(5 * time.Second))
		_, err := fmt.Fprint(w, frame)
		ok := err == nil && control.Flush() == nil
		_ = control.SetWriteDeadline(time.Time{})
		return ok
	}
	if !send("retry: 1000\n\n") {
		return
	}
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		batch, err := s.replay(ctx, after, high)
		if err != nil {
			return // EventSource resumes from the last delivered id.
		}
		for _, n := range batch {
			data, _ := json.Marshal(n)
			if ctx.Err() != nil || !send(fmt.Sprintf("id: %d\nevent: %s\ndata: %s\n\n", n.seq, n.kind, data)) {
				return
			}
			after = n.seq
		}
		select {
		case <-ctx.Done():
			return
		case <-heartbeat.C:
			if !send(": heartbeat\n\n") {
				return
			}
		case <-wake:
			high, wake = s.subscribe()
		}
	}
}
