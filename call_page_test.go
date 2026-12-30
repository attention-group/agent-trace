package main

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSessionCallPages(t *testing.T) {
	const addr = "127.0.0.1:19559"
	reader := indexedReader(t, "demo/codex")
	h := handler(addr, nil, reader)
	request := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "http://"+addr+path, nil))
		return w
	}
	key := keysForSession("codex", "/sample/shop", "example-login")
	base := "/api/sessions/" + key.SessionKey
	query := "?projectId=" + key.ProjectID
	if w := request(base + "/calls" + query); w.Code != 503 {
		t.Fatalf("unpublished snapshot got %d", w.Code)
	}
	if w := request("/api/sessions" + query); w.Code != 200 {
		t.Fatalf("list %d", w.Code)
	}
	snap := request(base + "/snapshot" + query)
	var current sessionSnapshot
	if err := json.Unmarshal(snap.Body.Bytes(), &current); err != nil || len(current.Calls) != 4 {
		t.Fatalf("fixture %v", err)
	}
	run1 := stableKey("call", key.SessionKey, "run-1")
	run2 := stableKey("call", key.SessionKey, "run-2")
	want := []string{}
	for _, c := range current.Calls {
		want = append(want, c.CallKey)
		if c.CallKey == run1 && (c.OK == nil || *c.OK != 0) {
			t.Fatal("expected failed run-1")
		}
		if c.CallKey == run2 && (c.OK == nil || *c.OK != 1) {
			t.Fatal("expected successful run-2")
		}
	}
	if want[0] != run2 || want[3] != run1 {
		t.Fatalf("fixture order %v", want)
	}

	type page struct {
		Items      []Call
		NextCursor *string
	}
	read := func(extra string) page {
		t.Helper()
		w := request(base + "/calls" + query + "&limit=2" + extra)
		var p page
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &p) != nil {
			t.Fatalf("calls %q status %d", extra, w.Code)
		}
		return p
	}
	first := read("")
	if len(first.Items) != 2 || first.NextCursor == nil {
		t.Fatal("first page")
	}
	cursor := "&cursor=" + url.QueryEscape(*first.NextCursor)
	last := read(cursor)
	if len(last.Items) != 2 || last.NextCursor != nil {
		t.Fatal("last page")
	}
	got := []string{}
	for _, c := range append(first.Items, last.Items...) {
		got = append(got, c.CallKey)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("paging %v", got)
	}
	for _, extra := range []string{"&tool=exec_command", "&status=failed"} {
		if w := request(base + "/calls" + query + cursor + extra); w.Code != 400 {
			t.Fatalf("changed filter got %d", w.Code)
		}
	}
	fail := read("&status=failed")
	if len(fail.Items) != 1 || fail.Items[0].CallKey != run1 {
		t.Fatal("failure filter")
	}
	exact := read("&callKey=" + run2)
	if len(exact.Items) != 1 || exact.Items[0].CallKey != run2 {
		t.Fatal("exact lookup")
	}
	for _, extra := range []string{"&limit=0", "&limit=101", "&status=other", "&projectId=other", "&cursor=bad"} {
		if w := request(base + "/calls" + query + extra); w.Code != 400 {
			t.Errorf("invalid %q got %d", extra, w.Code)
		}
	}
	if w := request(base + "/calls?projectId=other"); w.Code != 404 {
		t.Fatalf("foreign project got %d", w.Code)
	}
	// Same keys, order and length, but an updated status must invalidate old pages.
	current.Calls[0].OK = nil
	reader.publish(current)
	if w := request(base + "/calls" + query + cursor); w.Code != 409 {
		t.Fatalf("changed status got %d", w.Code)
	}
}

func TestTimelineSnapshotAcrossPages(t *testing.T) {
	dir := t.TempDir()
	demo, err := os.ReadFile("demo/codex/rollout-example.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name+".jsonl"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var log strings.Builder
	log.Write(demo)
	log.WriteByte('\n')
	for i := 0; i < 26; i++ {
		fmt.Fprintf(&log, `{"timestamp":"2026-02-11T10:00:00Z","type":"response_item","payload":{"type":"function_call","name":"read","call_id":"r%d"}}`+"\n", i)
	}
	write("paged", log.String())
	write("other", strings.ReplaceAll(string(demo), "example-login", "other"))

	const addr = "127.0.0.1:19559"
	reader := indexedReader(t, dir)
	h := handler(addr, nil, reader)
	if _, err := reader.snapshot(t.Context()); err != nil {
		t.Fatal(err)
	}
	get := func(session, path string, out any) {
		t.Helper()
		key := keysForSession("codex", "/sample/shop", session)
		w := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "http://"+addr+"/api/sessions/"+key.SessionKey+"/"+path, nil)
		q := req.URL.Query()
		q.Set("projectId", key.ProjectID)
		req.URL.RawQuery = q.Encode()
		h.ServeHTTP(w, req)
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), out) != nil {
			t.Fatalf("%s status %d", path, w.Code)
		}
	}
	var full sessionSnapshot
	get("example-login", "snapshot", &full)
	if len(full.Calls) != 30 {
		t.Fatalf("default snapshot has %d calls", len(full.Calls))
	}
	var first struct {
		Calls, Edits []Call
		NextCursor   string
		Tools        []string
		StartedAt    int64
	}
	get("example-login", "snapshot?view=timeline", &first)
	if len(first.Calls) != 25 || first.NextCursor == "" || first.StartedAt != full.Calls[29].At ||
		!slices.Equal(first.Tools, []string{"read", "exec_command", "apply_patch"}) ||
		len(first.Edits) != 2 || first.Edits[1].CallKey != full.Calls[28].CallKey || len(first.Edits[1].Files) != 1 || first.Edits[1].Files[0].Path != "src/login.ts" {
		t.Fatalf("timeline metadata: %d calls, %d edits, tools %v, start %d", len(first.Calls), len(first.Edits), first.Tools, first.StartedAt)
	}
	var last callPage
	get("example-login", "calls?cursor="+url.QueryEscape(first.NextCursor), &last)
	if len(last.Items) != 5 || last.NextCursor != nil {
		t.Fatal("missing final page")
	}
	for i, c := range first.Calls {
		if c.CallKey != full.Calls[i].CallKey {
			t.Fatalf("first page row %d", i)
		}
	}
	for i, c := range last.Items {
		if c.CallKey != full.Calls[i+25].CallKey {
			t.Fatalf("last page row %d", i)
		}
	}
	if first.Calls[24].At != last.Items[0].At || first.Calls[24].CallKey <= last.Items[0].CallKey {
		t.Fatal("wrong tie order across pages")
	}
	var foreign callPage
	get("other", "calls?tool=exec_command&callKey="+full.Calls[29].CallKey, &foreign)
	if foreign.Items == nil || len(foreign.Items) != 0 {
		t.Fatal("matched run-1 in another session")
	}
}
