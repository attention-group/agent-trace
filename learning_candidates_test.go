package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

type candidatesTestResponse struct {
	From      int64               `json:"from"`
	To        int64               `json:"to"`
	ProjectID string              `json:"projectId"`
	Projects  []learningProject   `json:"projects"`
	Items     []learningCandidate `json:"items"`
	Snippets  int                 `json:"snippets"`
}

func writeRolloutFile(t *testing.T, dir, name string, lines ...string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
}

func messageLine(at, role, text string) string {
	line, err := json.Marshal(map[string]any{
		"timestamp": at,
		"type":      "response_item",
		"payload": map[string]any{
			"type": "message",
			"role": role,
			"content": []map[string]string{
				{"type": "input_text", "text": text},
			},
		},
	})
	if err != nil {
		panic(err)
	}
	return string(line)
}

func getCandidates(t *testing.T, h http.Handler, addr, rawQuery string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://"+addr+"/api/learning/candidates?"+rawQuery, nil)
	req.Host = addr
	h.ServeHTTP(w, req)
	return w
}

func decodeCandidates(t *testing.T, w *httptest.ResponseRecorder) candidatesTestResponse {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("candidates status = %d, body = %s", w.Code, w.Body.String())
	}
	var out candidatesTestResponse
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode candidates: %v\n%s", err, w.Body.String())
	}
	return out
}

func TestLearnCandidatesListPositionsWithoutText(t *testing.T) {
	dir := t.TempDir()
	const secret = "private-question-content"
	writeRolloutFile(t, dir, "a.jsonl",
		`{"timestamp":"2026-03-01T10:00:00Z","type":"session_meta","payload":{"id":"s-a","cwd":"/synthetic/shop"}}`,
		`{"timestamp":"2026-03-01T10:01:00Z","type":"turn_context","payload":{"turn_id":"t-1"}}`,
		messageLine("2026-03-01T10:02:00Z", "user", secret),
		`{"timestamp":"2026-03-01T10:02:30Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"c1","arguments":"{}"}}`,
		`{"timestamp":"2026-03-01T10:03:00Z","type":"response_item","payload":{"type":"function_call_output","call_id":"c1","output":"Exit code: 0"}}`,
		messageLine("2026-03-01T10:04:00Z", "assistant", "private-answer-content"),
	)
	const addr = "127.0.0.1:9527"
	sessions := &sessionReader{dir: dir}
	h := handler(addr, nil, sessions)
	from, to := rangeQuery(t, "2026-03-01T09:00:00Z", "2026-03-01T11:00:00Z")
	w := getCandidates(t, h, addr, "from="+from+"&to="+to)
	got := decodeCandidates(t, w)
	if got.Items == nil || got.Projects == nil {
		t.Fatalf("projects and items must be arrays: %s", w.Body.String())
	}
	if len(got.Items) != 1 || got.Items[0].ProjectName != "shop" || got.Items[0].SnippetCount != 2 || len(got.Items[0].Snippets) != 2 {
		t.Fatalf("unexpected candidates: %+v", got.Items)
	}
	if got.Items[0].Snippets[0].Role != "user" || got.Items[0].Snippets[1].Role != "assistant" || got.Items[0].Snippets[0].Turn != 1 {
		t.Fatalf("unexpected snippet metadata: %+v", got.Items[0].Snippets)
	}
	if got.Items[0].Snippets[0].At > got.Items[0].Snippets[1].At {
		t.Fatalf("snippets are not sorted by message time: %+v", got.Items[0].Snippets)
	}
	if len(got.Items[0].Snippets[0].ID) != 64 || strings.ContainsAny(got.Items[0].Snippets[0].ID, " /\\") {
		t.Fatalf("snippet id should be an opaque digest: %q", got.Items[0].Snippets[0].ID)
	}
	body := w.Body.String()
	for _, forbidden := range []string{secret, "private-answer-content", dir, "a.jsonl"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("response leaked %q: %s", forbidden, body)
		}
	}
	if strings.Contains(body, `"content"`) || strings.Contains(body, `"text"`) {
		t.Fatalf("response must not carry message bodies: %s", body)
	}
}

func TestLearnCandidatesRangeAndAccessValidation(t *testing.T) {
	dir := t.TempDir()
	writeRolloutFile(t, dir, "a.jsonl",
		`{"timestamp":"2026-03-01T10:00:00Z","type":"session_meta","payload":{"id":"s-a","cwd":"/synthetic/shop"}}`,
		messageLine("2026-03-01T10:02:00Z", "user", "in-range question"),
	)
	const addr = "127.0.0.1:9528"
	sessions := &sessionReader{dir: dir}
	h := handler(addr, nil, sessions)

	for _, query := range []string{
		"",
		"from=1",
		"to=2",
		"from=abc&to=2",
		"from=-1&to=2",
		"from=10&to=10",
		"from=20&to=10",
	} {
		w := getCandidates(t, h, addr, query)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("query %q status = %d, want 400", query, w.Code)
		}
		if strings.Contains(w.Body.String(), dir) {
			t.Fatalf("error leaked a path: %s", w.Body.String())
		}
	}

	// No session directory (demo or legacy mode) cannot serve candidates.
	demo := handler(addr, nil, nil)
	if w := getCandidates(t, demo, addr, "from=1&to=2"); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("demo status = %d, want 503", w.Code)
	}

	// Existing local access protection still applies.
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://"+addr+"/api/learning/candidates?from=1&to=2", nil)
	req.Host = addr
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	h.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("cross-site status = %d, want 403", w.Code)
	}

	// Out-of-range message is not listed.
	beforeFrom, beforeTo := rangeQuery(t, "2026-03-01T09:00:00Z", "2026-03-01T10:01:00Z")
	got := decodeCandidates(t, getCandidates(t, h, addr, "from="+beforeFrom+"&to="+beforeTo))
	if len(got.Items) != 0 || got.Snippets != 0 {
		t.Fatalf("out-of-range message should be excluded: %+v", got)
	}
	inFrom, inTo := rangeQuery(t, "2026-03-01T09:00:00Z", "2026-03-01T11:00:00Z")
	inRange := decodeCandidates(t, getCandidates(t, h, addr, "from="+inFrom+"&to="+inTo))
	if len(inRange.Items) != 1 || inRange.Items[0].SnippetCount != 1 {
		t.Fatalf("in-range query should list the session: %+v", inRange)
	}
}

func rangeQuery(t *testing.T, from, to string) (string, string) {
	t.Helper()
	parse := func(value string) string {
		at, err := time.Parse(time.RFC3339, value)
		if err != nil {
			t.Fatal(err)
		}
		return strconv.FormatInt(at.UnixMilli(), 10)
	}
	return parse(from), parse(to)
}
