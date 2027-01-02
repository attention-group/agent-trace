package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Insert a commit after the replay boundary was captured but before the
// query. The next wake must deliver it exactly once.
type eventRecorder struct {
	*httptest.ResponseRecorder
	onFlush func()
}

func (w *eventRecorder) Flush() {
	w.ResponseRecorder.Flush()
	w.onFlush()
}

func TestEventsReplayAndFollow(t *testing.T) {
	s := indexedReader(t, t.TempDir())
	path := filepath.Join(s.dir, "events.jsonl")
	appendCall := func(n int) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.WriteString(strings.Replace(start, `"call_id":"x"`, fmt.Sprintf(`"call_id":"test-%d"`, n), 1)); err != nil {
			t.Fatal(err)
		}
		if err = f.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err = s.snapshot(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 9; i++ {
		appendCall(i)
	}
	const addr = "127.0.0.1:19529"
	h := handler(addr, nil, s)
	request := func(cursor string) *httptest.ResponseRecorder {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		req := httptest.NewRequestWithContext(ctx, "GET", "http://"+addr+"/api/events?after=2", nil)
		req.Header.Set("Last-Event-ID", cursor)
		w := httptest.NewRecorder()
		first := true
		h.ServeHTTP(&eventRecorder{w, func() {
			if first && cursor == "7" {
				first = false
				appendCall(10)
			}
			if strings.Contains(w.Body.String(), "id: 10\n") {
				cancel()
			}
		}}, req)
		return w
	}
	w := request("7")
	if w.Code != 200 || w.Header().Get("Content-Type") != "text/event-stream" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal(w.Code, w.Header())
	}
	frames := strings.Split(strings.TrimSpace(w.Body.String()), "\n\n")
	if len(frames) != 4 {
		t.Fatalf("expected retry and three notifications, got %q", frames)
	}
	session := keysForSession("codex", "/private/project", "test-1").SessionKey
	for i, frame := range frames[1:] {
		seq := 8 + i
		prefix := fmt.Sprintf("id: %d\nevent: call\ndata: ", seq)
		var keys map[string]string
		if !strings.HasPrefix(frame, prefix) || json.Unmarshal([]byte(strings.TrimPrefix(frame, prefix)), &keys) != nil ||
			len(keys) != 2 || keys["sessionKey"] != session || keys["callKey"] != stableKey("call", session, fmt.Sprintf("test-%d", seq)) {
			t.Fatalf("unexpected notification: %q", frame)
		}
	}
	if reset := request("42"); !strings.Contains(reset.Body.String(), "id: 10\nevent: reset\ndata: {}") {
		t.Fatal(reset.Body.String())
	}
	if bad := request("-1"); bad.Code != 400 {
		t.Fatal(bad.Code)
	}
}
