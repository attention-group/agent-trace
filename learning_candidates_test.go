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

// A rollout may write its first cwd after the first message. The whole file
// must still resolve to one project and one session instead of splitting into
// an "unspecified" copy and a named one.
func TestLearnCandidatesLateCwdKeepsOneSessionAndProject(t *testing.T) {
	dir := t.TempDir()
	writeRolloutFile(t, dir, "s2.jsonl",
		`{"timestamp":"2026-03-01T10:00:00Z","type":"session_meta","payload":{"id":"S2"}}`,
		messageLine("2026-03-01T10:01:00Z", "user", "S2 first question"),
		`{"timestamp":"2026-03-01T10:01:30Z","type":"turn_context","payload":{"turn_id":"S2-t1","cwd":"/sample/shop"}}`,
		messageLine("2026-03-01T10:02:00Z", "assistant", "S2 first answer"),
	)
	const addr = "127.0.0.1:9529"
	h := handler(addr, nil, &sessionReader{dir: dir})
	from, to := rangeQuery(t, "2026-03-01T09:00:00Z", "2026-03-01T11:00:00Z")
	got := decodeCandidates(t, getCandidates(t, h, addr, "from="+from+"&to="+to))
	if len(got.Items) != 1 || got.Items[0].SnippetCount != 2 || len(got.Items[0].Snippets) != 2 {
		t.Fatalf("late cwd split the session: %+v", got.Items)
	}
	if len(got.Projects) != 1 || got.Projects[0].Name != "shop" || got.Items[0].ProjectName != "shop" {
		t.Fatalf("late cwd must map the whole file to shop: %+v", got.Projects)
	}
	if got.Snippets != 2 {
		t.Fatalf("snippet total = %d, want 2", got.Snippets)
	}
	shopID := got.Projects[0].ProjectID
	filtered := decodeCandidates(t, getCandidates(t, h, addr, "from="+from+"&to="+to+"&projectId="+shopID))
	if len(filtered.Items) != 1 || filtered.Items[0].SnippetCount != 2 || filtered.Snippets != 2 {
		t.Fatalf("filtered shop must keep both snippets: %+v", filtered)
	}
}

func TestLearnCandidatesCrossMidnightAndPureQASessions(t *testing.T) {
	dir := t.TempDir()
	// S1 crosses midnight: 23:59 and 00:01 in Asia/Shanghai.
	writeRolloutFile(t, dir, "s1.jsonl",
		`{"timestamp":"2026-03-01T15:00:00Z","type":"session_meta","payload":{"id":"S1","cwd":"/sample/shop"}}`,
		`{"timestamp":"2026-03-01T15:00:00Z","type":"turn_context","payload":{"turn_id":"S1-t1"}}`,
		messageLine("2026-03-01T15:59:00Z", "user", "s1-before-midnight"),
		messageLine("2026-03-01T16:01:00Z", "assistant", "s1-after-midnight"),
	)
	// S2 is pure Q&A without any tool call.
	writeRolloutFile(t, dir, "s2.jsonl",
		`{"timestamp":"2026-03-01T16:00:00Z","type":"session_meta","payload":{"id":"S2","cwd":"/sample/notes"}}`,
		`{"timestamp":"2026-03-01T16:00:00Z","type":"turn_context","payload":{"turn_id":"S2-t1"}}`,
		messageLine("2026-03-01T16:02:00Z", "user", "s2 pure question"),
		messageLine("2026-03-01T16:03:00Z", "assistant", "s2 pure answer"),
	)
	// S3 lives in a third project and has an out-of-range question.
	writeRolloutFile(t, dir, "s3.jsonl",
		`{"timestamp":"2026-03-01T16:00:00Z","type":"session_meta","payload":{"id":"S3","cwd":"/sample/blog"}}`,
		`{"timestamp":"2026-03-01T16:00:00Z","type":"turn_context","payload":{"turn_id":"S3-t1"}}`,
		messageLine("2026-03-01T16:30:00Z", "user", "s3 in-range question"),
		messageLine("2026-03-03T10:00:00Z", "assistant", "EXCLUDED_3"),
	)
	const addr = "127.0.0.1:9526"
	h := handler(addr, nil, &sessionReader{dir: dir})
	// Local day 2026-03-02 in Asia/Shanghai: [03-01 16:00Z, 03-02 16:00Z).
	dayFrom, dayTo := rangeQuery(t, "2026-03-01T16:00:00Z", "2026-03-02T16:00:00Z")
	day := decodeCandidates(t, getCandidates(t, h, addr, "from="+dayFrom+"&to="+dayTo))
	if len(day.Items) != 3 || day.Snippets != 4 {
		t.Fatalf("day window items: %+v total=%d", day.Items, day.Snippets)
	}
	byProject := map[string]learningCandidate{}
	for _, item := range day.Items {
		byProject[item.ProjectName] = item
		for _, snippet := range item.Snippets {
			if snippet.At < day.From || snippet.At >= day.To {
				t.Fatalf("%s leaked an out-of-range snippet at %d", item.ProjectName, snippet.At)
			}
		}
	}
	if shop := byProject["shop"]; shop.SnippetCount != 1 || len(shop.Snippets) != 1 || shop.Snippets[0].Role != "assistant" {
		t.Fatalf("cross-midnight shop should keep only the in-range snippet: %+v", shop)
	}
	if notes := byProject["notes"]; notes.SnippetCount != 2 || len(notes.Snippets) != 2 {
		t.Fatalf("pure Q&A session should be listed: %+v", notes)
	}
	if blog := byProject["blog"]; blog.SnippetCount != 1 || len(blog.Snippets) != 1 {
		t.Fatalf("EXCLUDED_3 must stay outside the range: %+v", blog)
	}
	if w := getCandidates(t, h, addr, "from="+dayFrom+"&to="+dayTo); strings.Contains(w.Body.String(), "EXCLUDED_3") ||
		strings.Contains(w.Body.String(), "pure question") || strings.Contains(w.Body.String(), "s1-before-midnight") {
		t.Fatalf("candidates leaked message text: %s", w.Body.String())
	}

	// Switching projects returns only the selected project's candidates.
	var shopID, notesID string
	for _, project := range day.Projects {
		switch project.Name {
		case "shop":
			shopID = project.ProjectID
		case "notes":
			notesID = project.ProjectID
		}
	}
	if shopID == "" || notesID == "" || len(day.Projects) != 3 {
		t.Fatalf("unexpected project options: %+v", day.Projects)
	}
	shopOnly := decodeCandidates(t, getCandidates(t, h, addr, "from="+dayFrom+"&to="+dayTo+"&projectId="+shopID))
	if len(shopOnly.Items) != 1 || shopOnly.Items[0].ProjectID != shopID || shopOnly.Snippets != 1 {
		t.Fatalf("shop filter leaked other projects: %+v", shopOnly.Items)
	}
	notesOnly := decodeCandidates(t, getCandidates(t, h, addr, "from="+dayFrom+"&to="+dayTo+"&projectId="+notesID))
	if len(notesOnly.Items) != 1 || notesOnly.Items[0].ProjectID != notesID || notesOnly.Snippets != 2 {
		t.Fatalf("notes filter leaked other projects: %+v", notesOnly.Items)
	}

	// The first day only holds S1's before-midnight snippet.
	firstFrom, firstTo := rangeQuery(t, "2026-03-01T15:00:00Z", "2026-03-01T16:00:00Z")
	first := decodeCandidates(t, getCandidates(t, h, addr, "from="+firstFrom+"&to="+firstTo))
	if len(first.Items) != 1 || first.Items[0].ProjectName != "shop" || first.Items[0].SnippetCount != 1 ||
		first.Items[0].Snippets[0].Role != "user" {
		t.Fatalf("first day should only list the pre-midnight snippet: %+v", first.Items)
	}
}

func TestLearnCandidatesLeaveNoQuestionTextInIndex(t *testing.T) {
	dir := t.TempDir()
	const question = "synthetic-secret-question-7719"
	const answer = "synthetic-secret-answer-7719"
	writeRolloutFile(t, dir, "s2.jsonl",
		`{"timestamp":"2026-03-01T10:00:00Z","type":"session_meta","payload":{"id":"S2","cwd":"/sample/shop"}}`,
		`{"timestamp":"2026-03-01T10:00:00Z","type":"turn_context","payload":{"turn_id":"S2-t1"}}`,
		messageLine("2026-03-01T10:01:00Z", "user", question),
		messageLine("2026-03-01T10:02:00Z", "assistant", answer),
	)
	dbPath := filepath.Join(t.TempDir(), "trace.db")
	idx := startIndex(dbPath)
	<-idx.done
	if idx.err != nil {
		t.Fatal(idx.err)
	}
	t.Cleanup(func() { idx.db.Close() })
	reader := &sessionReader{dir: dir, index: idx}
	if _, err := reader.snapshot(t.Context()); err != nil {
		t.Fatal(err)
	}
	const addr = "127.0.0.1:9525"
	h := handler(addr, nil, reader)
	from, to := rangeQuery(t, "2026-03-01T09:00:00Z", "2026-03-01T11:00:00Z")
	got := decodeCandidates(t, getCandidates(t, h, addr, "from="+from+"&to="+to))
	if len(got.Items) != 1 || got.Items[0].SnippetCount != 2 {
		t.Fatalf("unexpected candidates: %+v", got.Items)
	}
	check := func(body []byte, label string) {
		t.Helper()
		for _, secret := range []string{question, answer} {
			if strings.Contains(string(body), secret) {
				t.Fatalf("%s stored or returned raw message text %q", label, secret)
			}
		}
	}
	check(getCandidates(t, h, addr, "from="+from+"&to="+to).Body.Bytes(), "candidates response")
	if _, err := idx.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	check(raw, "sqlite index")
	wal, err := os.ReadFile(dbPath + "-wal")
	if err == nil {
		check(wal, "sqlite wal")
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
