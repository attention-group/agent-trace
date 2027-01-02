package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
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
	ExpiresAt       int64                    `json:"expiresAt"`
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

func previewMux(reader *sessionReader) (*http.ServeMux, *learningPreviewStore) {
	previews := newLearningPreviewStore()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/learning/preview", func(w http.ResponseWriter, r *http.Request) {
		serveLearningPreview(w, r, reader, previews)
	})
	mux.HandleFunc("DELETE /api/learning/preview/{id}", func(w http.ResponseWriter, r *http.Request) {
		serveLearningPreviewCancel(w, r, previews)
	})
	return mux, previews
}

func deletePreview(t *testing.T, h http.Handler, addr, id string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodDelete, "http://"+addr+"/api/learning/preview/"+id, nil)
	req.Host = addr
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func previewWindow(t *testing.T, fromText, toText string) (int64, int64) {
	t.Helper()
	fromRaw, toRaw := rangeQuery(t, fromText, toText)
	fromMS, _ := strconv.ParseInt(fromRaw, 10, 64)
	toMS, _ := strconv.ParseInt(toRaw, 10, 64)
	return fromMS, toMS
}

func TestLearningPreviewRedactsSensitiveContent(t *testing.T) {
	dir := t.TempDir()
	const secret = "sk-synthetic-secret-1234567890"
	writeRolloutFile(t, dir, "shop.jsonl",
		`{"timestamp":"2026-03-02T01:00:00Z","type":"session_meta","payload":{"id":"shop-session","cwd":"/sample/shop"}}`,
		`{"timestamp":"2026-03-02T02:00:00Z","type":"turn_context","payload":{"turn_id":"shop-t1"}}`,
		messageLine("2026-03-02T02:00:00Z", "user", "please use "+secret+" and password=hunter2 to login"),
		messageLine("2026-03-02T02:01:00Z", "assistant", "run this patch:\n```diff\n+return user?.id;\n```\nbefore block\n-----BEGIN PRIVATE KEY-----\nSYNTHETIC_KEY_BODY\n-----END PRIVATE KEY-----\n\nCommand output:\nSYNTHETIC_RESULT\n\n*** Begin Patch\n*** Add File: demo.txt\n+SYNTHETIC_PATCH\n*** End Patch\nafter block\nExit code: 0\nplain answer stays"),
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
	for _, forbidden := range []string{secret, "hunter2", "return user?.id", "EXCLUDED_3", dir, "shop.jsonl",
		"SYNTHETIC_KEY_BODY", "SYNTHETIC_RESULT", "SYNTHETIC_PATCH", "-----BEGIN PRIVATE KEY-----", "*** Begin Patch"} {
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
		!strings.Contains(got.Snippets[1].Text, "[已移除凭据]") || !strings.Contains(got.Snippets[1].Text, "[已移除命令结果]") ||
		!strings.Contains(got.Snippets[1].Text, "[已移除补丁]") ||
		!strings.Contains(got.Snippets[1].Text, "before block") || !strings.Contains(got.Snippets[1].Text, "after block") ||
		!strings.Contains(got.Snippets[1].Text, "plain answer stays") {
		t.Fatalf("assistant snippet should drop patch, key and command output: %+v", got.Snippets[1])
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
	first, _, ok := store.put(learningPreviewEntry{From: 1, To: 2, Digest: "d"})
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
		id, _, ok := store.put(learningPreviewEntry{From: 1, To: 2, Digest: "d"})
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

func TestRedactLearningTextBlocks(t *testing.T) {
	sample := "before block\n" +
		"-----BEGIN PRIVATE KEY-----\nSYNTHETIC_KEY_BODY\n-----END PRIVATE KEY-----\n\n" +
		"Command output:\nSYNTHETIC_RESULT\nmore output\n\n" +
		"*** Begin Patch\n*** Add File: demo.txt\n+SYNTHETIC_PATCH\n*** End Patch\n" +
		"after block"
	text, changed := redactLearningText(sample)
	if !changed {
		t.Fatal("block redaction should report a change")
	}
	for _, forbidden := range []string{"SYNTHETIC_KEY_BODY", "SYNTHETIC_RESULT", "more output", "SYNTHETIC_PATCH",
		"BEGIN PRIVATE KEY", "Begin Patch", "End Patch"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("redacted text leaked %q: %q", forbidden, text)
		}
	}
	for _, want := range []string{"before block", "after block", "[已移除凭据]", "[已移除命令结果]", "[已移除补丁]"} {
		if !strings.Contains(text, want) {
			t.Fatalf("redacted text missing %q: %q", want, text)
		}
	}
	unclosedKey, changed := redactLearningText("keep before\n-----BEGIN PRIVATE KEY-----\nSYNTHETIC_KEY_BODY\nkeep after")
	if !changed || strings.Contains(unclosedKey, "SYNTHETIC_KEY_BODY") || !strings.Contains(unclosedKey, "keep before") {
		t.Fatalf("unclosed key block = %q", unclosedKey)
	}
	unclosedPatch, changed := redactLearningText("keep first\n*** Begin Patch\n*** Add File: x\n+SYNTHETIC_PATCH")
	if !changed || strings.Contains(unclosedPatch, "SYNTHETIC_PATCH") || !strings.Contains(unclosedPatch, "keep first") {
		t.Fatalf("unclosed patch block = %q", unclosedPatch)
	}
	unclosedFence, changed := redactLearningText("lead\n```go\nsecret code")
	if !changed || strings.Contains(unclosedFence, "secret code") || !strings.Contains(unclosedFence, "lead") {
		t.Fatalf("unclosed fence = %q", unclosedFence)
	}
	command, _ := redactLearningText("Command output:\nRESULT_LINE\nmore output\n\nafter command")
	if strings.Contains(command, "RESULT_LINE") || strings.Contains(command, "more output") || !strings.Contains(command, "after command") {
		t.Fatalf("command output block = %q", command)
	}
}

func TestVerifyLearningPreviewHitRejectsReplacedFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "shop.jsonl")
	writeRolloutFile(t, dir, "shop.jsonl",
		`{"timestamp":"2026-03-02T01:00:00Z","type":"session_meta","payload":{"id":"shop-session","cwd":"/sample/shop"}}`,
		`{"timestamp":"2026-03-02T02:00:00Z","type":"turn_context","payload":{"turn_id":"shop-t1"}}`,
		messageLine("2026-03-02T02:00:00Z", "user", "shop question"),
	)
	hits, err := buildLearningPreviewHits(context.Background(), dir)
	if err != nil || len(hits) != 1 {
		t.Fatalf("hits = %d, err = %v", len(hits), err)
	}
	var hit learningPreviewHit
	for _, item := range hits {
		hit = item
	}
	text, err := verifyLearningPreviewHit(hit)
	if err != nil || text != "shop question" {
		t.Fatalf("initial verify = %q, %v", text, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Replace the file with a new inode carrying identical bytes: the line
	// digest still matches, so only the opened file identity catches it.
	replacement := filepath.Join(dir, "replacement.tmp")
	if err := os.WriteFile(replacement, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	if text, err := verifyLearningPreviewHit(hit); !errors.Is(err, ErrLearningSourceChanged) || text != "" {
		t.Fatalf("replaced file verify = %q, %v", text, err)
	}
}

func TestLearningPreviewRedactsInResponseAndMemory(t *testing.T) {
	dir := t.TempDir()
	writeRolloutFile(t, dir, "shop.jsonl",
		`{"timestamp":"2026-03-02T01:00:00Z","type":"session_meta","payload":{"id":"shop-session","cwd":"/sample/shop"}}`,
		`{"timestamp":"2026-03-02T02:00:00Z","type":"turn_context","payload":{"turn_id":"shop-t1"}}`,
		messageLine("2026-03-02T02:00:00Z", "user", "visible before\n-----BEGIN PRIVATE KEY-----\nSYNTHETIC_KEY_BODY\n-----END PRIVATE KEY-----\n\nCommand output:\nSYNTHETIC_RESULT\n\n*** Begin Patch\n*** Add File: demo.txt\n+SYNTHETIC_PATCH\n*** End Patch\nvisible after"),
	)
	writeRolloutFile(t, dir, "notes.jsonl",
		`{"timestamp":"2026-03-02T01:00:00Z","type":"session_meta","payload":{"id":"notes-session","cwd":"/sample/notes"}}`,
		`{"timestamp":"2026-03-02T02:00:00Z","type":"turn_context","payload":{"turn_id":"notes-t1"}}`,
		messageLine("2026-03-02T02:03:00Z", "assistant", "EXCLUDED_3"),
	)
	addr := "127.0.0.1:19571"
	reader := &sessionReader{dir: dir}
	h := handler(addr, nil, reader)
	from, to := previewWindow(t, "2026-03-02T01:00:00Z", "2026-03-03T01:00:00Z")
	sel := previewSelection(t, h, addr, from, to, "shop")
	mux, previews := previewMux(reader)
	w := postPreview(t, mux, addr, sel)
	if w.Code != http.StatusOK {
		t.Fatalf("preview status = %d, body = %s", w.Code, w.Body.String())
	}
	forbidden := []string{"SYNTHETIC_KEY_BODY", "SYNTHETIC_RESULT", "SYNTHETIC_PATCH", "EXCLUDED_3", "BEGIN PRIVATE KEY", "Begin Patch"}
	checks := []struct {
		name string
		text string
	}{
		{"http response", w.Body.String()},
	}
	previews.mu.Lock()
	for id, entry := range previews.entries {
		data, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		checks = append(checks, struct {
			name string
			text string
		}{"memory preview " + id, string(data)})
	}
	count := len(previews.entries)
	previews.mu.Unlock()
	if count != 1 {
		t.Fatalf("stored previews = %d, want 1", count)
	}
	for _, check := range checks {
		for _, item := range forbidden {
			if strings.Contains(check.text, item) {
				t.Fatalf("%s leaked %q: %s", check.name, item, check.text)
			}
		}
		for _, want := range []string{"visible before", "visible after", "[已移除凭据]", "[已移除命令结果]", "[已移除补丁]"} {
			if !strings.Contains(check.text, want) {
				t.Fatalf("%s missing %q: %s", check.name, want, check.text)
			}
		}
	}
}

func TestLearningPreviewRejectsTrailingPayloadsWithoutStoring(t *testing.T) {
	dir := t.TempDir()
	writeRolloutFile(t, dir, "shop.jsonl",
		`{"timestamp":"2026-03-02T01:00:00Z","type":"session_meta","payload":{"id":"shop-session","cwd":"/sample/shop"}}`,
		`{"timestamp":"2026-03-02T02:00:00Z","type":"turn_context","payload":{"turn_id":"shop-t1"}}`,
		messageLine("2026-03-02T02:00:00Z", "user", "shop question"),
	)
	addr := "127.0.0.1:19572"
	reader := &sessionReader{dir: dir}
	h := handler(addr, nil, reader)
	from, to := previewWindow(t, "2026-03-02T01:00:00Z", "2026-03-03T01:00:00Z")
	sel := previewSelection(t, h, addr, from, to)
	raw, err := json.Marshal(sel)
	if err != nil {
		t.Fatal(err)
	}
	mux, previews := previewMux(reader)
	for name, body := range map[string]string{
		"trailing open object": string(raw) + "{",
		"trailing object":      string(raw) + "{}",
		"oversized whitespace": string(raw) + strings.Repeat(" ", learningPreviewBody),
	} {
		w := postPreview(t, mux, addr, body)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s status = %d, body = %s", name, w.Code, w.Body.String())
		}
		previews.mu.Lock()
		stored := len(previews.entries)
		previews.mu.Unlock()
		if stored != 0 {
			t.Fatalf("%s stored %d previews", name, stored)
		}
	}
	if w := postPreview(t, mux, addr, sel); w.Code != http.StatusOK {
		t.Fatalf("valid preview status = %d, body = %s", w.Code, w.Body.String())
	}
	previews.mu.Lock()
	stored := len(previews.entries)
	previews.mu.Unlock()
	if stored != 1 {
		t.Fatalf("stored previews = %d, want 1", stored)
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

func TestLearningPreviewBindsTargetContentAndExpiry(t *testing.T) {
	dir := t.TempDir()
	writeRolloutFile(t, dir, "shop.jsonl",
		`{"timestamp":"2026-03-02T01:00:00Z","type":"session_meta","payload":{"id":"shop-session","cwd":"/sample/shop"}}`,
		`{"timestamp":"2026-03-02T02:00:00Z","type":"turn_context","payload":{"turn_id":"shop-t1"}}`,
		messageLine("2026-03-02T02:00:00Z", "user", "shop question"),
		messageLine("2026-03-02T02:01:00Z", "assistant", "shop answer"),
	)
	addr := "127.0.0.1:19581"
	reader := &sessionReader{dir: dir}
	h := handler(addr, nil, reader)
	from, to := previewWindow(t, "2026-03-02T00:00:00Z", "2026-03-03T00:00:00Z")
	sel := previewSelection(t, h, addr, from, to)
	mux, previews := previewMux(reader)
	w := postPreview(t, mux, addr, sel)
	if w.Code != http.StatusOK {
		t.Fatalf("preview status = %d, body = %s", w.Code, w.Body.String())
	}
	var got previewTestResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Target != "offline-mock" || got.ExpiresAt <= 0 || len(got.Snippets) != 2 {
		t.Fatalf("unexpected preview: %+v", got)
	}
	previews.mu.Lock()
	entry, ok := previews.entries[got.PreviewID]
	previews.mu.Unlock()
	if !ok {
		t.Fatal("preview entry missing")
	}
	if entry.Target != "offline-mock" || entry.ContentDigest == "" || entry.Digest != got.SelectionDigest {
		t.Fatalf("entry not bound to target and digests: %+v", entry)
	}
	if len(entry.Items) != 2 || len(entry.Snippets) != 2 || entry.Items[0].SnippetID != got.Snippets[0].SnippetID {
		t.Fatalf("entry not bound to the picked items: %+v", entry)
	}
	if entry.Expires.UnixMilli() != got.ExpiresAt {
		t.Fatalf("expiresAt %d does not match stored expiry %d", got.ExpiresAt, entry.Expires.UnixMilli())
	}
	if entry.ContentDigest == learningPreviewContentDigest("other-target", entry.Digest, entry.Snippets) {
		t.Fatal("content digest must include the target")
	}
	// An unsupported target is rejected before anything is stored.
	bad := map[string]any{"from": sel.From, "to": sel.To, "items": sel.Items, "target": "cloud-model"}
	w = postPreview(t, mux, addr, bad)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"code":"target"`) {
		t.Fatalf("unsupported target status = %d, body = %s", w.Code, w.Body.String())
	}
	previews.mu.Lock()
	stored := len(previews.entries)
	previews.mu.Unlock()
	if stored != 1 {
		t.Fatalf("stored previews = %d, want 1", stored)
	}
	explicit := map[string]any{"from": sel.From, "to": sel.To, "items": sel.Items, "target": "offline-mock"}
	if w := postPreview(t, mux, addr, explicit); w.Code != http.StatusOK {
		t.Fatalf("explicit offline-mock status = %d, body = %s", w.Code, w.Body.String())
	}
}

func TestLearningPreviewCancelInvalidatesCredential(t *testing.T) {
	dir := t.TempDir()
	writeRolloutFile(t, dir, "shop.jsonl",
		`{"timestamp":"2026-03-02T01:00:00Z","type":"session_meta","payload":{"id":"shop-session","cwd":"/sample/shop"}}`,
		`{"timestamp":"2026-03-02T02:00:00Z","type":"turn_context","payload":{"turn_id":"shop-t1"}}`,
		messageLine("2026-03-02T02:00:00Z", "user", "shop question"),
	)
	addr := "127.0.0.1:19582"
	reader := &sessionReader{dir: dir}
	h := handler(addr, nil, reader)
	from, to := previewWindow(t, "2026-03-02T00:00:00Z", "2026-03-03T00:00:00Z")
	sel := previewSelection(t, h, addr, from, to)
	mux, previews := previewMux(reader)
	w := postPreview(t, mux, addr, sel)
	if w.Code != http.StatusOK {
		t.Fatalf("preview status = %d, body = %s", w.Code, w.Body.String())
	}
	var got previewTestResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	del := deletePreview(t, mux, addr, got.PreviewID)
	if del.Code != http.StatusOK || del.Header().Get("Cache-Control") != "no-store" ||
		!strings.Contains(del.Body.String(), `"cancelled":true`) {
		t.Fatalf("cancel status = %d, body = %s", del.Code, del.Body.String())
	}
	if _, ok := previews.get(got.PreviewID); ok {
		t.Fatal("cancelled preview should be gone")
	}
	if again := deletePreview(t, mux, addr, got.PreviewID); !strings.Contains(again.Body.String(), `"cancelled":false`) {
		t.Fatalf("second cancel body = %s", again.Body.String())
	}
	if unknown := deletePreview(t, mux, addr, "missing-id"); unknown.Code != http.StatusOK ||
		!strings.Contains(unknown.Body.String(), `"cancelled":false`) {
		t.Fatalf("unknown cancel status = %d, body = %s", unknown.Code, unknown.Body.String())
	}
	if _, err := verifyLearningPreviewForGeneration(context.Background(), dir, previews, got.PreviewID, "", &sel); !errors.Is(err, ErrLearningPreviewInvalid) {
		t.Fatalf("cancelled preview verify err = %v", err)
	}
	now := time.Unix(5000, 0)
	store := newLearningPreviewStore()
	store.now = func() time.Time { return now }
	expiring, _, ok := store.put(learningPreviewEntry{From: 1, To: 2, Digest: "d", Target: "offline-mock"})
	if !ok {
		t.Fatal("put failed")
	}
	now = now.Add(learningPreviewTTL + time.Second)
	if store.cancel(expiring) {
		t.Fatal("cancelling an expired preview should report false")
	}
}

func TestLearningPreviewVerifyForGenerationRechecksBinding(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "shop.jsonl")
	writeRolloutFile(t, dir, "shop.jsonl",
		`{"timestamp":"2026-03-02T01:00:00Z","type":"session_meta","payload":{"id":"shop-session","cwd":"/sample/shop"}}`,
		`{"timestamp":"2026-03-02T02:00:00Z","type":"turn_context","payload":{"turn_id":"shop-t1"}}`,
		messageLine("2026-03-02T02:00:00Z", "user", "shop question"),
		messageLine("2026-03-02T02:01:00Z", "assistant", "shop answer"),
	)
	addr := "127.0.0.1:19583"
	reader := &sessionReader{dir: dir}
	h := handler(addr, nil, reader)
	from, to := previewWindow(t, "2026-03-02T00:00:00Z", "2026-03-03T00:00:00Z")
	sel := previewSelection(t, h, addr, from, to)
	mux, previews := previewMux(reader)
	w := postPreview(t, mux, addr, sel)
	if w.Code != http.StatusOK {
		t.Fatalf("preview status = %d, body = %s", w.Code, w.Body.String())
	}
	var got previewTestResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	entry, err := verifyLearningPreviewForGeneration(context.Background(), dir, previews, got.PreviewID, "", &sel)
	if err != nil || len(entry.Snippets) != 2 || entry.Target != "offline-mock" {
		t.Fatalf("verify ok case = %+v, %v", entry, err)
	}
	if _, err := verifyLearningPreviewForGeneration(context.Background(), dir, previews, got.PreviewID, "", nil); err != nil {
		t.Fatalf("verify without selection = %v", err)
	}
	if _, err := verifyLearningPreviewForGeneration(context.Background(), dir, previews, got.PreviewID, "cloud-model", &sel); !errors.Is(err, ErrLearningPreviewInvalid) {
		t.Fatalf("other target err = %v", err)
	}
	if _, err := verifyLearningPreviewForGeneration(context.Background(), dir, previews, "missing-id", "", &sel); !errors.Is(err, ErrLearningPreviewInvalid) {
		t.Fatalf("missing preview err = %v", err)
	}
	otherWindow := learningSelection{From: sel.From + 1, To: sel.To, Items: sel.Items}
	if _, err := verifyLearningPreviewForGeneration(context.Background(), dir, previews, got.PreviewID, "", &otherWindow); !errors.Is(err, ErrLearningPreviewInvalid) {
		t.Fatalf("other window err = %v", err)
	}
	otherPicks := learningSelection{From: sel.From, To: sel.To, Items: sel.Items[:1]}
	if _, err := verifyLearningPreviewForGeneration(context.Background(), dir, previews, got.PreviewID, "", &otherPicks); !errors.Is(err, ErrLearningPreviewInvalid) {
		t.Fatalf("other picks err = %v", err)
	}
	// A stored entry whose text no longer matches its content digest fails.
	previews.mu.Lock()
	tampered := previews.entries[got.PreviewID]
	tampered.Snippets[0].Text = "tampered text"
	previews.entries[got.PreviewID] = tampered
	previews.mu.Unlock()
	if _, err := verifyLearningPreviewForGeneration(context.Background(), dir, previews, got.PreviewID, "", &sel); !errors.Is(err, ErrLearningPreviewInvalid) {
		t.Fatalf("tampered content err = %v", err)
	}
	previews.mu.Lock()
	restored := previews.entries[got.PreviewID]
	restored.Snippets[0].Text = got.Snippets[0].Text
	previews.entries[got.PreviewID] = restored
	previews.mu.Unlock()
	// Expiry is checked at generation time as well.
	base := time.Now()
	previews.now = func() time.Time { return base.Add(learningPreviewTTL + time.Second) }
	if _, err := verifyLearningPreviewForGeneration(context.Background(), dir, previews, got.PreviewID, "", &sel); !errors.Is(err, ErrLearningPreviewInvalid) {
		t.Fatalf("expired preview err = %v", err)
	}
	previews.now = time.Now
	// Changed source material must be confirmed again, not generated from.
	w = postPreview(t, mux, addr, sel)
	if w.Code != http.StatusOK {
		t.Fatalf("fresh preview status = %d, body = %s", w.Code, w.Body.String())
	}
	var fresh previewTestResponse
	if err := json.Unmarshal(w.Body.Bytes(), &fresh); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	rewritten := bytes.Replace(raw, []byte("shop answer"), []byte("shop answer v2"), 1)
	if err := os.WriteFile(path, rewritten, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := verifyLearningPreviewForGeneration(context.Background(), dir, previews, fresh.PreviewID, "", &sel); !errors.Is(err, ErrLearningSourceChanged) {
		t.Fatalf("changed source err = %v", err)
	}
}

type onceContext struct {
	context.Context
	once sync.Once
	hook func()
}

func (c *onceContext) Err() error {
	c.once.Do(c.hook)
	return c.Context.Err()
}

func TestLearningPreviewVerifyRechecksCancelAndExpiryDuringReadback(t *testing.T) {
	dir := t.TempDir()
	writeRolloutFile(t, dir, "shop.jsonl",
		`{"timestamp":"2026-03-02T01:00:00Z","type":"session_meta","payload":{"id":"shop-session","cwd":"/sample/shop"}}`,
		`{"timestamp":"2026-03-02T02:00:00Z","type":"turn_context","payload":{"turn_id":"shop-t1"}}`,
		messageLine("2026-03-02T02:00:00Z", "user", "shop question"),
		messageLine("2026-03-02T02:05:00Z", "assistant", "shop answer"),
	)
	addr := "127.0.0.1:19584"
	reader := &sessionReader{dir: dir}
	h := handler(addr, nil, reader)
	from, to := previewWindow(t, "2026-03-02T00:00:00Z", "2026-03-03T00:00:00Z")
	sel := previewSelection(t, h, addr, from, to)
	mux, previews := previewMux(reader)
	create := func() previewTestResponse {
		t.Helper()
		w := postPreview(t, mux, addr, sel)
		if w.Code != http.StatusOK {
			t.Fatalf("preview status = %d, body = %s", w.Code, w.Body.String())
		}
		var got previewTestResponse
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.PreviewID == "" || len(got.Snippets) != 2 {
			t.Fatalf("unexpected preview response: %+v", got)
		}
		return got
	}
	t.Run("cancelled during readback", func(t *testing.T) {
		got := create()
		ctx := &onceContext{Context: context.Background(), hook: func() { previews.cancel(got.PreviewID) }}
		entry, err := verifyLearningPreviewForGeneration(ctx, dir, previews, got.PreviewID, "", &sel)
		if !errors.Is(err, ErrLearningPreviewInvalid) || entry.Target != "" || len(entry.Snippets) != 0 || len(entry.Items) != 0 {
			t.Fatalf("verify after cancel during readback = %+v, %v", entry, err)
		}
		if _, ok := previews.get(got.PreviewID); ok {
			t.Fatal("preview should stay cancelled")
		}
	})
	t.Run("expired during readback", func(t *testing.T) {
		base := time.Now()
		now := base
		previews.now = func() time.Time { return now }
		defer func() { previews.now = time.Now }()
		got := create()
		ctx := &onceContext{Context: context.Background(), hook: func() { now = base.Add(learningPreviewTTL + time.Second) }}
		entry, err := verifyLearningPreviewForGeneration(ctx, dir, previews, got.PreviewID, "", &sel)
		if !errors.Is(err, ErrLearningPreviewInvalid) || entry.Target != "" || len(entry.Snippets) != 0 || len(entry.Items) != 0 {
			t.Fatalf("verify after expiry during readback = %+v, %v", entry, err)
		}
		if _, ok := previews.get(got.PreviewID); ok {
			t.Fatal("expired preview should be dropped")
		}
	})
}
