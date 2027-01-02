package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLiveCommitAndRecovery(t *testing.T) {
	dir := t.TempDir()
	s := indexedReader(t, dir)
	db := s.index.db
	a, b := filepath.Join(dir, "a.jsonl"), filepath.Join(dir, "b.jsonl")
	appendLine := func(path, text string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err = f.WriteString(text); err != nil {
			t.Fatal(err)
		}
	}
	scan := func(seq int64, partial int, retry bool) {
		t.Helper()
		if _, err := s.snapshot(t.Context()); err != nil {
			t.Fatal(err)
		}
		var n, maxSeq int64
		err := db.QueryRow("SELECT count(*),coalesce(max(seq),0) FROM notifications").Scan(&n, &maxSeq)
		p := s.indexStatus()
		if err != nil || n != seq || maxSeq != seq || s.index.live.Seq != seq || p.Partial != partial || p.Retryable != retry {
			t.Fatalf("seq=%d rows=%d progress=%+v err=%v", maxSeq, n, p, err)
		}
	}
	silent := func(ch <-chan struct{}) {
		t.Helper()
		select {
		case <-ch:
			t.Fatal("unexpected wakeup")
		default:
		}
	}
	_, first := s.subscribe()
	appendLine(a, start[:len(start)-6])
	scan(0, 1, false)
	silent(first)
	appendLine(b, strings.Replace(start, "test-1", "test-2", 1))
	scan(1, 1, false)
	_, next := s.subscribe()
	// Fail after both the change and its notification were staged.
	if _, err := db.Exec(`CREATE TEMP TABLE fault(enabled INTEGER); INSERT INTO fault VALUES(1);
      CREATE TEMP TRIGGER fail_live AFTER UPDATE ON import_cursors
      WHEN (SELECT enabled FROM fault) BEGIN SELECT RAISE(ABORT,'rollback'); END;`); err != nil {
		t.Fatal(err)
	}
	appendLine(a, start[len(start)-6:])
	committed := s.index.live.CommittedAt
	scan(1, 1, true)
	silent(next)
	if s.index.live.CommittedAt != committed {
		t.Fatal("failed transaction changed commit time")
	}
	if _, err := db.Exec("UPDATE fault SET enabled=0"); err != nil {
		t.Fatal(err)
	}
	scan(2, 0, false)
	// Neither subscriber received until now. Both transactions still finished.
	for _, ch := range []<-chan struct{}{first, next} {
		select {
		case <-ch:
		default:
			t.Fatal("missed committed update")
		}
	}
	_, idle := s.subscribe()
	appendLine(filepath.Join(dir, "copy.jsonl"), start)
	scan(2, 0, false)
	silent(idle)
	appendLine(b, `{"type":"response_item","timestamp":"2025-01-02T00:00:02Z","payload":{"type":"function_call_output","call_id":"x","output":"Exit code: 0"}}`+"\n")
	scan(3, 0, false)
	scan(3, 0, false)
	var keys, sessions, completed int
	if err := db.QueryRow(`SELECT count(DISTINCT n.call_key),count(DISTINCT n.session_key),
        sum(n.seq=3 AND t.status='success') FROM notifications n JOIN tool_calls t USING(call_key,session_key)`).
		Scan(&keys, &sessions, &completed); err != nil || keys != 2 || sessions != 2 || completed != 1 {
		t.Fatalf("keys=%d sessions=%d completed=%d err=%v", keys, sessions, completed, err)
	}
	if err := os.WriteFile(a, nil, 0600); err != nil {
		t.Fatal(err)
	}
	scan(4, 0, false)
	var kind string
	if err := db.QueryRow("SELECT kind FROM notifications WHERE seq=4").Scan(&kind); err != nil || kind != "reset" {
		t.Fatal(kind, err)
	}
}

func TestLiveWatchShutdown(t *testing.T) {
	s := indexedReader(t, t.TempDir())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := os.WriteFile(filepath.Join(s.dir, "live.jsonl"), []byte(start), 0600); err != nil {
		t.Fatal(err)
	}
	_, changed := s.subscribe()
	done := make(chan error, 1)
	go func() {
		done <- s.serveIndexed(ctx, &http.Server{Addr: "127.0.0.1:0", Handler: http.NotFoundHandler()})
	}()
	select {
	case <-changed:
	case err := <-done:
		t.Fatalf("early exit: %v", err)
	case <-time.After(8 * time.Second):
		t.Fatal("no background commit")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("shutdown blocked")
	}
	if s.index.db.Ping() == nil {
		t.Fatal("database still open")
	}
}

func TestLiveMigrationAndRetention(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := openSQLite(path, "mode=rwc")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(indexSchema + fingerprintTable + ";" + sourceCallsTable + ";PRAGMA user_version=2"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	s := &sessionReader{dir: dir, index: startIndex(path)}
	<-s.index.done
	if s.index.err != nil {
		t.Fatal(s.index.err)
	}
	defer s.index.db.Close()
	var data strings.Builder
	for i := range 1026 {
		data.WriteString(strings.Replace(start, `"call_id":"x"`, fmt.Sprintf(`"call_id":"x%d"`, i), 1))
	}
	if err := os.WriteFile(filepath.Join(dir, "many.jsonl"), []byte(data.String()), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.snapshot(t.Context()); err != nil {
		t.Fatal(err)
	}
	var first, n int
	if err := s.index.db.QueryRow("SELECT min(seq),count(*) FROM notifications").Scan(&first, &n); err != nil || first != 3 || n != 1024 {
		t.Fatal(first, n, err)
	}
	if batch, err := s.replay(t.Context(), 1, 1026); err != nil || len(batch) != 1 || batch[0].kind != "reset" || batch[0].seq != 1026 {
		t.Fatal("expired position must reset", err)
	}
	if batch, err := s.replay(t.Context(), 2, 1026); err != nil || len(batch) != 1024 || batch[0].seq != 3 {
		t.Fatal("oldest retained notification must replay", err)
	}
	before := s.index.live.CommittedAt
	if !s.unchanged(t.Context()) {
		t.Fatal("idle poll requested full scan")
	}
	if err := os.WriteFile(filepath.Join(dir, "meta.jsonl"), []byte(`{"type":"session_meta","payload":{"id":"no-calls"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if s.unchanged(t.Context()) {
		t.Fatal("new file missed")
	}
	if _, err := s.snapshot(t.Context()); err != nil {
		t.Fatal(err)
	}
	last := s.index.live.CommittedAt
	if last < before || s.index.live.Seq != 1026 {
		t.Fatal("metadata-only commit changed notification cursor")
	}
	s.index.db.Close()
	reopened := startIndex(path)
	<-reopened.done
	if reopened.err != nil {
		t.Fatal(reopened.err)
	}
	defer reopened.db.Close()
	if reopened.live.Seq != 1026 || reopened.live.CommittedAt != last || last == 0 {
		t.Fatalf("lost progress: %+v", reopened.live)
	}
	s.index = reopened
	if _, err := s.snapshot(t.Context()); err != nil || reopened.live.Seq != 1026 {
		t.Fatal("duplicate after restart", err)
	}
}

func TestLiveDisabled(t *testing.T) {
	const addr = "127.0.0.1:19527"
	for _, s := range []*sessionReader{nil, {dir: t.TempDir()}} {
		s.watch(t.Context(), time.Second)
		for _, path := range []string{"/api/live/status", "/api/events"} {
			w := httptest.NewRecorder()
			handler(addr, nil, s).ServeHTTP(w, httptest.NewRequest("GET", "http://"+addr+path, nil))
			if w.Code != 404 {
				t.Fatalf("unexpected %s: %d", path, w.Code)
			}
		}
	}
}

func TestLiveForegroundNotice(t *testing.T) {
	dir := t.TempDir()
	s := indexedReader(t, dir)
	path := filepath.Join(dir, "a.jsonl")
	write := func(data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	scan := func() {
		t.Helper()
		if _, err := s.snapshot(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	write(start)
	scan()
	write(strings.Replace(start, "test-1", "test-2", 1) + "bad\n")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, wake := s.subscribe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.watch(ctx, 10*time.Millisecond)
	}()
	select {
	case <-wake:
	case <-time.After(3 * time.Second):
		t.Fatal("background rebuild timed out")
	}
	// The wakeup signals a committed transaction. Read under the scanner
	// lock before cancelling so publication of the snapshot finishes too.
	p := s.indexStatus()
	cancel()
	<-done
	if p.Rebuilt != 1 || p.Skipped != 1 {
		t.Fatalf("background rebuild: %+v", p)
	}
	scan()
	if p := s.indexStatus(); p.Rebuilt != 1 {
		t.Fatalf("foreground lost rebuild: %+v", p)
	}
	scan()
	if p := s.indexStatus(); p.Rebuilt != 0 {
		t.Fatalf("repeated rebuild: %+v", p)
	}

	// Restart against the same cursor. An unrelated background scan before
	// and after the foreground refresh must neither drop nor rearm the notice.
	s = &sessionReader{dir: dir, index: s.index}
	background := func() {
		t.Helper()
		if _, err := s.scan(t.Context(), true); err != nil {
			t.Fatal(err)
		}
	}
	background()
	background()
	scan()
	background()
	if p := s.indexStatus(); p.Resumed != 1 || p.Rebuilt != 0 {
		t.Fatalf("lost resume: %+v", p)
	}
	scan()
	if p := s.indexStatus(); p.Resumed != 0 {
		t.Fatalf("repeated resume: %+v", p)
	}
}
