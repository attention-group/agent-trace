package main

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"
)

const retainedEvents = 1024

// Keep only identifiers for replay. Always retain the newest row so SQLite
// cannot reuse a committed sequence number when pruning older entries.
const notificationTable = `CREATE TABLE notifications (
  seq INTEGER PRIMARY KEY,
  kind TEXT NOT NULL CHECK (kind IN ('call','reset')),
  session_key TEXT,
  call_key TEXT,
  at_ms INTEGER NOT NULL
) STRICT`

// A batch can advance a cursor without producing any call notification.
const checkpointTable = `CREATE TABLE live_checkpoint (
  id INTEGER PRIMARY KEY CHECK (id=1),
  committed_at INTEGER NOT NULL
) STRICT`

// Protected by sessionReader.mu after index initialization.
type liveState struct {
	Seq         int64 `json:"seq"`
	CommittedAt int64 `json:"committedAt"`
	LastSuccess int64 `json:"lastSuccess"`
	changed     chan struct{}
}

func (l *liveState) commit(tx *sql.Tx) error {
	var seq int64
	if err := tx.QueryRow("SELECT coalesce(max(seq),0) FROM notifications").Scan(&seq); err != nil {
		return err
	}
	if seq > retainedEvents && seq != l.Seq {
		if _, err := tx.Exec("DELETE FROM notifications WHERE seq<=?", seq-retainedEvents); err != nil {
			return err
		}
	}
	now := time.Now().UnixMilli()
	if _, err := tx.Exec(`INSERT INTO live_checkpoint VALUES (1,?) ON CONFLICT(id) DO UPDATE SET committed_at=excluded.committed_at`, now); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	l.CommittedAt = now
	if seq != l.Seq {
		l.Seq = seq
		if l.changed != nil {
			close(l.changed)
			l.changed = nil
		}
	}
	return nil
}

// Take the replay boundary and subscribe atomically. After each wakeup
// consumers read rows since their own cursor. No per-client queues or sends.
func (s *sessionReader) subscribe() (int64, <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := &s.index.live
	if l.changed == nil {
		l.changed = make(chan struct{})
	}
	return l.Seq, l.changed
}

func (s *sessionReader) serveLiveStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	select {
	case <-s.index.done:
	case <-r.Context().Done():
		return
	}
	if s.index.err != nil {
		http.Error(w, "index unavailable", http.StatusServiceUnavailable)
		return
	}
	if r.URL.Query().Get("refresh") == "1" {
		if _, err := s.scan(r.Context(), true); err != nil {
			http.Error(w, "scan unavailable", http.StatusServiceUnavailable)
			return
		}
	}
	s.mu.Lock()
	state := struct {
		indexStatus
		liveState
		Recent *[]liveCall `json:"recent,omitempty"`
	}{indexStatus: s.progress(), liveState: s.index.live}
	published := s.published
	s.mu.Unlock()
	if r.URL.Query().Get("recent") == "1" || r.URL.Query().Get("refresh") == "1" {
		recent := recentCalls(published, r.URL.Query()["sessionKey"])
		state.Recent = &recent
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(state)
}

// Live is a summary, with no command body, files or source positions.
type liveCall struct {
	SessionKey string `json:"sessionKey"`
	CallKey    string `json:"callKey"`
	At         int64  `json:"at"`
	Project    string `json:"project"`
	Session    string `json:"session"`
	Tool       string `json:"tool"`
	Status     string `json:"status"`
}

// Published calls are already sorted newest first within each session.
func recentCalls(published map[sessionKeys]*sessionData, sessions []string) []liveCall {
	const size = 20
	result := make([]liveCall, 0, size)
	for keys, data := range published {
		if len(sessions) > 0 && !slices.Contains(sessions, keys.SessionKey) {
			continue
		}
		for _, c := range data.calls[:min(size, len(data.calls))] {
			result = append(result, liveCall{keys.SessionKey, c.CallKey, c.At, c.Project, c.Session, c.Tool, callState(c)})
		}
	}
	slices.SortFunc(result, func(a, b liveCall) int {
		return cmp.Or(cmp.Compare(b.At, a.At), cmp.Compare(b.CallKey, a.CallKey))
	})
	return result[:min(size, len(result))]
}

// Avoid copying and sorting the entire call history on idle ticks.
// Any uncertainty, including a failed import, goes through the normal reader.
func (s *sessionReader) unchanged(ctx context.Context) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.files == nil || s.index.retryable {
		return false
	}
	count := 0
	err := filepath.WalkDir(s.dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if path == s.dir && !entry.IsDir() {
			return fs.ErrInvalid
		}
		if !entry.Type().IsRegular() || filepath.Ext(path) != ".jsonl" {
			return nil
		}
		old := s.files[path]
		info, err := entry.Info()
		if err != nil || old == nil || old.info.Size() != info.Size() || !old.info.ModTime().Equal(info.ModTime()) || !os.SameFile(old.info, info) {
			return fs.ErrInvalid
		}
		count++
		return nil
	})
	if err != nil || count != len(s.files) {
		return false
	}
	s.index.live.LastSuccess = time.Now().UnixMilli()
	return true
}

func (s *sessionReader) watch(ctx context.Context, interval time.Duration) {
	if s == nil || s.index == nil {
		return
	}
	select {
	case <-ctx.Done():
		return
	case <-s.index.done:
		if s.index.err != nil {
			return
		}
	}
	timer := time.NewTimer(interval)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			// Share the foreground importer and its retry state. Wait a full
			// interval after each scan, even if the last one ran slowly.
			if !s.unchanged(ctx) {
				_, _ = s.scan(ctx, true)
			}
			timer.Reset(interval)
		}
	}
}

func (s *sessionReader) serveIndexed(ctx context.Context, server *http.Server) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	server.BaseContext = func(net.Listener) context.Context { return ctx }
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.watch(ctx, 2*time.Second)
	}()
	stopped := make(chan error, 1)
	go func() {
		<-ctx.Done()
		timeout, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		stopped <- server.Shutdown(timeout)
	}()
	err := server.ListenAndServe()
	cancel()
	<-done
	shutdownErr := <-stopped
	<-s.index.done
	if s.index.db != nil {
		s.index.db.Close()
	}
	if !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return shutdownErr
}
