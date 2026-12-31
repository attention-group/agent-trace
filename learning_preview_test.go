package main

import (
	"bytes"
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

type previewTestResponse struct {
	PreviewID       string                   `json:"previewId"`
	From            int64                    `json:"from"`
	To              int64                    `json:"to"`
	Target          string                   `json:"target"`
	SelectionDigest string                   `json:"selectionDigest"`
	Sessions        []string                 `json:"sessions"`
	Snippets        []learningPreviewSnippet `json:"snippets"`
	ModelCalls      int                      `json:"modelCalls"`
}

func postPreview(t *testing.T, h http.Handler, addr string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var data []byte
	switch value := body.(type) {
	case string:
		data = []byte(value)
	default:
		var err error
		data, err = json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(http.MethodPost, "http://"+addr+"/api/learning/preview", bytes.NewReader(data))
	req.Host = addr
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func previewSelection(t *testing.T, h http.Handler, addr string, from, to int64, projects ...string) learningSelection {
	t.Helper()
	got := decodeCandidates(t, getCandidates(t, h, addr, "from="+strconv.FormatInt(from, 10)+"&to="+strconv.FormatInt(to, 10)))
	allowed := map[string]bool{}
	for _, name := range projects {
		allowed[name] = true
	}
	sel := learningSelection{From: from, To: to}
	for _, item := range got.Items {
		if len(allowed) > 0 && !allowed[item.ProjectName] {
			continue
		}
		for _, snippet := range item.Snippets {
			sel.Items = append(sel.Items, learningSelectionItem{
				ProjectID:  item.ProjectID,
				SessionKey: item.SessionKey,
				SnippetID:  snippet.ID,
			})
		}
	}
	return sel
}

func TestLearningPreviewRedactsSensitiveContent(t *testing.T) {
	dir := t.TempDir()
	const secret = "sk-synthetic-secret-1234567890"
	writeRolloutFile(t, dir, "shop.jsonl",
		`{"timestamp":"2026-03-02T01:00:00Z","type":"session_meta","payload":{"id":"shop-session","cwd":"/sample/shop"}}`,
		`{"timestamp":"2026-03-02T02:00:00Z","type":"turn_context","payload":{"turn_id":"shop-t1"}}`,
		messageLine("2026-03-02T02:00:00Z", "user", "please use "+secret+" and password=hunter2 to login"),
		"{\"timestamp\":\"2026-03-02T02:01:00Z\",\"type\":\"response_item\",\"payload\":{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"run this patch:\\n```diff\\n+return user?.id;\\n```\\nExit code: 0\\nplain answer stays\"}]}}",
		messageLine("2026-03-02T02:02:00Z", "assistant", "second plain answer"),
	)
	writeRolloutFile(t, dir, "blog.jsonl",
		`{"timestamp":"2026-03-02T01:00:00Z","type":"session_meta","payload":{"id":"blog-session","cwd":"/sample/blog"}}`,
		`{"timestamp":"2026-03-02T02:00:00Z","type":"turn_context","payload":{"turn_id":"blog-t1"}}`,
		messageLine("2026-03-02T02:03:00Z", "assistant", "EXCLUDED_3"),
	)
	addr := "127.0.0.1:19561"
	h := handler(addr, nil, &sessionReader{dir: dir})
	fromRaw, toRaw := rangeQuery(t, "2026-03-02T00:00:00Z", "2026-03-03T00:00:00Z")
	from, _ := strconv.ParseInt(fromRaw, 10, 64)
	to, _ := strconv.ParseInt(toRaw, 10, 64)
	// Only the shop session is picked: the blog session (EXCLUDED_3) is not
	// part of the selection even though it falls inside the same window.
	sel := previewSelection(t, h, addr, from, to, "shop")
	if len(sel.Items) != 3 {
		t.Fatalf("selected %d shop snippets, want 3: %+v", len(sel.Items), sel.Items)
	}
	w := postPreview(t, h, addr, sel)
	if w.Code != http.StatusOK {
		t.Fatalf("preview status = %d, body = %s", w.Code, w.Body.String())
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("preview response must not be cached")
	}
	body := w.Body.String()
	for _, forbidden := range []string{secret, "hunter2", "return user?.id", "EXCLUDED_3", dir, "shop.jsonl"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("preview leaked %q: %s", forbidden, body)
		}
	}
	var got previewTestResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.PreviewID == "" || got.Target != "offline-mock" || got.ModelCalls != 0 || got.SelectionDigest == "" {
		t.Fatalf("unexpected preview header: %+v", got)
	}
	if got.From != from || got.To != to || len(got.Sessions) != 1 || len(got.Snippets) != 3 {
		t.Fatalf("unexpected preview scope: %+v", got)
	}
	if got.Snippets[0].Role != "user" || !got.Snippets[0].Redacted ||
		!strings.Contains(got.Snippets[0].Text, "[已移除凭据]") || strings.Contains(got.Snippets[0].Text, secret) {
		t.Fatalf("user snippet was not redacted: %+v", got.Snippets[0])
	}
	if !got.Snippets[1].Redacted || strings.Contains(got.Snippets[1].Text, "return user?.id") ||
		!strings.Contains(got.Snippets[1].Text, "[已移除代码块]") || strings.Contains(got.Snippets[1].Text, "Exit code: 0") ||
		!strings.Contains(got.Snippets[1].Text, "plain answer stays") {
		t.Fatalf("assistant snippet should drop patch and command output: %+v", got.Snippets[1])
	}
	if got.Snippets[2].Text != "second plain answer" || got.Snippets[2].Redacted {
		t.Fatalf("plain snippet changed: %+v", got.Snippets[2])
	}
	// The returned preview only carries redacted text and a digest; asking
	// again with the same selection issues a separate in-memory previewId.
	second := postPreview(t, h, addr, sel)
	var again previewTestResponse
	if err := json.Unmarshal(second.Body.Bytes(), &again); err != nil {
		t.Fatal(err)
	}
	if again.PreviewID == got.PreviewID {
		t.Fatal("each preview should get its own temporary ID")
	}
}

func TestLearningPreviewRejectsInvalidAndOutOfRangeSelections(t *testing.T) {
	dir := t.TempDir()
	writeRolloutFile(t, dir, "shop.jsonl",
		`{"timestamp":"2026-03-02T01:00:00Z","type":"session_meta","payload":{"id":"shop-session","cwd":"/sample/shop"}}`,
		`{"timestamp":"2026-03-02T02:00:00Z","type":"turn_context","payload":{"turn_id":"shop-t1"}}`,
		messageLine("2026-03-02T02:00:00Z", "user", "shop question"),
	)
	addr := "127.0.0.1:19562"
	h := handler(addr, nil, &sessionReader{dir: dir})
	fromRaw, toRaw := rangeQuery(t, "2026-03-02T00:00:00Z", "2026-03-03T00:00:00Z")
	from, _ := strconv.ParseInt(fromRaw, 10, 64)
	to, _ := strconv.ParseInt(toRaw, 10, 64)
	good := previewSelection(t, h, addr, from, to)
	if len(good.Items) != 1 {
		t.Fatalf("fixture picked %d items", len(good.Items))
	}
	cases := []struct {
		name string
		body any
		want int
	}{
		{"malformed json", "{", http.StatusBadRequest},
		{"unknown field", map[string]any{"from": from, "to": to, "items": good.Items, "extra": 1}, http.StatusBadRequest},
		{"empty items", learningSelection{From: from, To: to}, http.StatusBadRequest},
		{"reversed window", learningSelection{From: to, To: from, Items: good.Items}, http.StatusBadRequest},
		{"unknown snippet", learningSelection{From: from, To: to, Items: []learningSelectionItem{{ProjectID: good.Items[0].ProjectID, SessionKey: good.Items[0].SessionKey, SnippetID: "forged-snippet"}}}, http.StatusConflict},
		{"other project", learningSelection{From: from, To: to, Items: []learningSelectionItem{{ProjectID: "other-project", SessionKey: good.Items[0].SessionKey, SnippetID: good.Items[0].SnippetID}}}, http.StatusConflict},
		{"window excludes snippet", learningSelection{From: from, To: from + 1, Items: good.Items}, http.StatusConflict},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := postPreview(t, h, addr, tc.body)
			if w.Code != tc.want {
				t.Fatalf("status = %d, want %d, body = %s", w.Code, tc.want, w.Body.String())
			}
			if w.Code == http.StatusConflict {
				if w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Body.String(), `"code":"reselect"`) {
					t.Fatalf("conflict response = %s", w.Body.String())
				}
				if strings.Contains(w.Body.String(), good.Items[0].SnippetID) || strings.Contains(w.Body.String(), "forged-snippet") {
					t.Fatalf("conflict echoed a snippet id: %s", w.Body.String())
				}
			}
		})
	}
	// The unconfigured demo/old mode has no session directory to re-read.
	w := postPreview(t, handler(addr, nil, &sessionReader{}), addr, good)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("unavailable status = %d", w.Code)
	}
}

func TestLearningPreviewDetectsReplacedSources(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "shop.jsonl")
	writeRolloutFile(t, dir, "shop.jsonl",
		`{"timestamp":"2026-03-02T01:00:00Z","type":"session_meta","payload":{"id":"shop-session","cwd":"/sample/shop"}}`,
		`{"timestamp":"2026-03-02T02:00:00Z","type":"turn_context","payload":{"turn_id":"shop-t1"}}`,
		messageLine("2026-03-02T02:00:00Z", "user", "shop question"),
	)
	addr := "127.0.0.1:19563"
	h := handler(addr, nil, &sessionReader{dir: dir})
	fromRaw, toRaw := rangeQuery(t, "2026-03-02T00:00:00Z", "2026-03-03T00:00:00Z")
	from, _ := strconv.ParseInt(fromRaw, 10, 64)
	to, _ := strconv.ParseInt(toRaw, 10, 64)
	old := previewSelection(t, h, addr, from, to)
	if len(old.Items) != 1 {
		t.Fatalf("fixture picked %d items", len(old.Items))
	}
	// Rewrite the message line in place: the old snippet ID no longer exists.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	rewritten := bytes.Replace(raw, []byte("shop question"), []byte("shop changed question"), 1)
	if err := os.WriteFile(path, rewritten, 0600); err != nil {
		t.Fatal(err)
	}
	if w := postPreview(t, h, addr, old); w.Code != http.StatusConflict {
		t.Fatalf("rewritten source status = %d, body = %s", w.Code, w.Body.String())
	}
	// Re-listing returns a new snippet ID that previews the new line.
	fresh := previewSelection(t, h, addr, from, to)
	if len(fresh.Items) != 1 || fresh.Items[0].SnippetID == old.Items[0].SnippetID {
		t.Fatalf("changed source should assign a new snippet id: %+v vs %+v", fresh.Items, old.Items)
	}
	w := postPreview(t, h, addr, fresh)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "shop changed question") {
		t.Fatalf("fresh preview status = %d, body = %s", w.Code, w.Body.String())
	}
	// Deleting the source makes the stored selection stale again.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if w := postPreview(t, h, addr, fresh); w.Code != http.StatusConflict {
		t.Fatalf("removed source status = %d, body = %s", w.Code, w.Body.String())
	}
}

func TestLearningPreviewStoreExpiresAndBounds(t *testing.T) {
	now := time.Unix(1000, 0)
	store := newLearningPreviewStore()
	store.now = func() time.Time { return now }
	first, ok := store.put(learningPreviewEntry{From: 1, To: 2, Digest: "d"})
	if !ok {
		t.Fatal("put failed")
	}
	if _, ok := store.get(first); !ok {
		t.Fatal("fresh preview missing")
	}
	now = now.Add(learningPreviewTTL + time.Second)
	if _, ok := store.get(first); ok {
		t.Fatal("expired preview should be gone")
	}
	var last string
	for range learningPreviewMax + 5 {
		id, ok := store.put(learningPreviewEntry{From: 1, To: 2, Digest: "d"})
		if !ok {
			t.Fatal("put failed")
		}
		last = id
	}
	store.mu.Lock()
	size := len(store.entries)
	store.mu.Unlock()
	if size > learningPreviewMax {
		t.Fatalf("store kept %d entries, cap is %d", size, learningPreviewMax)
	}
	if _, ok := store.get(last); !ok {
		t.Fatal("most recent preview should still be stored")
	}
}

func TestRedactLearningTextPatterns(t *testing.T) {
	text, changed := redactLearningText("token=abcd1234 and ghp_12345678abcdef and normal text")
	if !changed || strings.Contains(text, "abcd1234") || strings.Contains(text, "ghp_12345678abcde") || !strings.Contains(text, "normal text") {
		t.Fatalf("redacted = %q", text)
	}
	diff, changed := redactLearningText("before\ndiff --git a/a b/a\n@@ -1 +1 @@\n-old\n+new\nafter")
	if !changed || strings.Contains(diff, "+new") || strings.Contains(diff, "-old") || !strings.Contains(diff, "before") || !strings.Contains(diff, "after") {
		t.Fatalf("diff redacted = %q", diff)
	}
	long := strings.Repeat("界", learningPreviewRunes+1)
	cut, truncated := truncateLearningText(long, learningPreviewRunes)
	if !truncated || strings.ContainsRune(cut, '\uFFFD') || len([]rune(cut)) != learningPreviewRunes+1 {
		t.Fatalf("truncated text has %d runes", len([]rune(cut)))
	}
}
