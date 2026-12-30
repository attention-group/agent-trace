package main

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"slices"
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
	foreign := read("&callKey=" + stableKey("call", "other", "run-1"))
	if len(foreign.Items) != 0 {
		t.Fatal("foreign key matched")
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
