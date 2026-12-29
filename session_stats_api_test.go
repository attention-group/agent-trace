package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

type statsAPIResponse struct {
	sessionStats
	SessionKey   string               `json:"sessionKey"`
	ProjectID    string               `json:"projectId"`
	Scope        statsScope           `json:"scope"`
	Trend        *contextTrend        `json:"trend"`
	Observations []sessionObservation `json:"observations"`
	Sources      []string             `json:"sources"`
}

func getStats(t *testing.T, h http.Handler, addr, path string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://"+addr+path, nil)
	req.Host = addr
	h.ServeHTTP(w, req)
	return w
}

func decodeStats(t *testing.T, w *httptest.ResponseRecorder) statsAPIResponse {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("stats status = %d, body = %s", w.Code, w.Body.String())
	}
	var out statsAPIResponse
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode stats: %v\n%s", err, w.Body.String())
	}
	return out
}

func TestSessionStatsEndpointExampleLogin(t *testing.T) {
	const addr = "127.0.0.1:9527"
	reader := indexedReader(t, "demo/codex")
	snap, err := reader.snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	key := snap.Context[0].SessionKey
	projectID := snap.Context[0].ProjectID
	h := handler(addr, nil, reader)

	// projectId is required; the session key alone does not scope the lookup.
	got := decodeStats(t, getStats(t, h, addr, "/api/sessions/"+key+"/stats?projectId="+projectID))
	if got.SessionKey != key || got.ProjectID != projectID {
		t.Fatalf("unexpected identity: %+v", got)
	}
	if got.Scope != (statsScope{Calls: 4, Points: 8}) {
		t.Fatalf("unexpected scope: %+v", got.Scope)
	}
	if got.Calls != (callCounts{Total: 4, Success: 3, Failed: 1}) {
		t.Fatalf("unexpected calls: %+v", got.Calls)
	}
	if got.Duration.Samples != 2 || got.Duration.MeanMs == nil || *got.Duration.MeanMs != 60000 {
		t.Fatalf("unexpected duration: %+v", got.Duration)
	}
	if got.Input.Peak == nil || *got.Input.Peak != 12500 || got.Input.Latest == nil || *got.Input.Latest != 3900 ||
		got.Input.Compactions != 1 || got.Input.ValidPoints != 7 {
		t.Fatalf("unexpected input: %+v", got.Input)
	}
	if got.Cost != nil {
		t.Fatalf("cost must stay unknown, got %v", *got.Cost)
	}
	if got.Trend == nil || got.Trend.Metrics.Peak == nil || *got.Trend.Metrics.Peak != 12500 ||
		got.Trend.Metrics.LargestIncrease == nil || *got.Trend.Metrics.LargestIncrease != 2600 ||
		len(got.Trend.Steps) != 8 || len(got.Observations) != 8 {
		t.Fatalf("unexpected trend: %+v", got.Trend)
	}
	if len(got.Sources) != 1 || got.Sources[0] != "token_count" {
		t.Fatalf("unexpected sources: %v", got.Sources)
	}

	// Explicit projectId selects the same session and rejects a mismatched project.
	if same := decodeStats(t, getStats(t, h, addr, "/api/sessions/"+key+"/stats?projectId="+projectID)); same.Input.Peak == nil || *same.Input.Peak != 12500 {
		t.Fatalf("explicit projectId changed stats: %+v", same.Input)
	}
	if w := getStats(t, h, addr, "/api/sessions/"+key+"/stats?projectId=wrong"); w.Code != http.StatusNotFound {
		t.Fatalf("mismatched project status = %d, want 404", w.Code)
	}

	// Callers that only need the card can skip trend and observations.
	only := decodeStats(t, getStats(t, h, addr, "/api/sessions/"+key+"/stats?projectId="+projectID+"&include=stats"))
	if only.Input.Peak == nil || *only.Input.Peak != 12500 || only.Trend != nil || len(only.Observations) != 0 {
		t.Fatalf("include=stats leaked trend: %+v", only)
	}
}

func TestSessionStatsEndpointSwitchesSessions(t *testing.T) {
	dir := t.TempDir()
	const second = `{"timestamp":"2025-01-02T00:00:00Z","type":"session_meta","payload":{"id":"test-2","cwd":"/private/project"}}
{"timestamp":"2025-01-02T00:00:01Z","type":"token_usage_record","payload":{"response_id":"r1","usage":{"input_tokens":800,"cached_input_tokens":300}}}
`
	if err := os.WriteFile(filepath.Join(dir, "a.jsonl"), []byte(start), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.jsonl"), []byte(second), 0600); err != nil {
		t.Fatal(err)
	}
	const addr = "127.0.0.1:9528"
	reader := indexedReader(t, dir)
	snap, err := reader.snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Context) != 1 || snap.Context[0].Input == nil || *snap.Context[0].Input != 800 {
		t.Fatalf("need one usage point for test-2, got %+v", snap.Context)
	}
	keyB := snap.Context[0].SessionKey
	keyA := keysForSession("codex", "/private/project", "test-1").SessionKey
	projectA, projectB := keysForSession("codex", "/private/project", "test-1").ProjectID, snap.Context[0].ProjectID
	h := handler(addr, nil, reader)

	a := decodeStats(t, getStats(t, h, addr, "/api/sessions/"+keyA+"/stats?projectId="+projectA))
	if a.Input.Peak != nil || a.Input.ValidPoints != 0 {
		t.Fatalf("session A has no usage points: %+v", a.Input)
	}
	if a.Calls.Total != 1 || a.Calls.Pending != 1 {
		t.Fatalf("session A call state: %+v", a.Calls)
	}
	b := decodeStats(t, getStats(t, h, addr, "/api/sessions/"+keyB+"/stats?projectId="+projectB))
	if b.Input.Peak == nil || *b.Input.Peak != 800 || b.Input.ValidPoints != 1 {
		t.Fatalf("session B peak: %+v", b.Input)
	}
	// Switching back must not leak B's peak into A.
	again := decodeStats(t, getStats(t, h, addr, "/api/sessions/"+keyA+"/stats?projectId="+projectA))
	if again.Input.Peak != nil || again.Scope.Points != 0 {
		t.Fatalf("stale stats leaked across sessions: %+v", again)
	}
	if w := getStats(t, h, addr, "/api/sessions/unknown-key/stats?projectId=unknown"); w.Code != http.StatusNotFound {
		t.Fatalf("unknown session status = %d, want 404", w.Code)
	}
}

func TestSessionStatsEndpointKeepsZeroDurationAndSeparatesCachedInput(t *testing.T) {
	const log = `{"timestamp":"2025-01-02T00:00:00Z","type":"session_meta","payload":{"id":"zero-duration","cwd":"/private/project"}}
{"timestamp":"2025-01-02T00:00:01Z","type":"turn_context","payload":{"turn_id":"turn-a"}}
{"timestamp":"2025-01-02T00:00:01Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"x","arguments":"private"}}
{"timestamp":"2025-01-02T00:00:01Z","type":"response_item","payload":{"type":"function_call_output","call_id":"x","output":"ok"}}
{"timestamp":"2025-01-02T00:00:02Z","type":"token_usage_record","payload":{"response_id":"r1","usage":{"input_tokens":88,"cached_input_tokens":77,"output_tokens":5}}}
`
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "zero.jsonl"), []byte(log), 0600); err != nil {
		t.Fatal(err)
	}
	reader := indexedReader(t, dir)
	snap, err := reader.snapshot(t.Context())
	if err != nil || len(snap.Calls) != 1 {
		t.Fatalf("snapshot: %v calls=%d", err, len(snap.Calls))
	}
	key := snap.Context[0].SessionKey
	projectID := snap.Context[0].ProjectID
	const addr = "127.0.0.1:9529"
	h := handler(addr, nil, reader)
	got := decodeStats(t, getStats(t, h, addr, "/api/sessions/"+key+"/stats?projectId="+projectID))
	if got.Duration.Samples != 1 || got.Duration.MeanMs == nil || *got.Duration.MeanMs != 0 {
		t.Fatalf("measured zero duration must stay 0: %+v", got.Duration)
	}
	if got.Input.Peak == nil || *got.Input.Peak != 88 || got.Input.Latest == nil || *got.Input.Latest != 88 {
		t.Fatalf("cached input must not be added to input: %+v", got.Input)
	}
	if got.Trend == nil || got.Trend.Metrics.Peak == nil || *got.Trend.Metrics.Peak != 88 {
		t.Fatalf("trend peak must use input only: %+v", got.Trend)
	}
	if got.Cost != nil {
		t.Fatalf("missing cost must stay unknown: %v", got.Cost)
	}
}

func TestSessionStatsEndpointUnavailableStates(t *testing.T) {
	// Legacy/demo mode has no read-only snapshot and cannot serve stats.
	const addr = "127.0.0.1:9530"
	if w := getStats(t, handler(addr, nil, nil), addr, "/api/sessions/x/stats?projectId=p"); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("legacy mode status = %d, want 503", w.Code)
	}
	if w := getStats(t, handler(addr, nil, nil), addr, "/api/sessions/x/stats"); w.Code != http.StatusBadRequest {
		t.Fatalf("missing projectId status = %d, want 400", w.Code)
	}
	// Indexed reader before any published snapshot can retry later.
	cold := &sessionReader{dir: t.TempDir(), index: startIndex(filepath.Join(t.TempDir(), "cold.db"))}
	<-cold.index.done
	defer cold.index.db.Close()
	if w := getStats(t, handler(addr, nil, cold), addr, "/api/sessions/x/stats?projectId=x"); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("cold index status = %d, want 503", w.Code)
	}
}
