package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSessionPage(t *testing.T) {
	dir := t.TempDir()
	var want []string
	for i := 0; i < 52; i++ {
		root, id := "/sample/shop", fmt.Sprintf("session-%02d", i%51)
		if i == 51 {
			root = "/other/shop"
		} else {
			want = append(want, keysForSession("codex", root, id).SessionKey)
		}
		data := strings.NewReplacer("test-1", id, "/private/project", root).Replace(start)
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%02d.jsonl", i)), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	slices.Sort(want)
	slices.Reverse(want)
	const host = "127.0.0.1:19547"
	get := func(h http.Handler, query string) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "http://"+host+"/api/sessions?"+query, nil))
		return w
	}
	t.Run("no index", func(t *testing.T) {
		if got := get(handler(host, nil, &sessionReader{dir: dir}), "").Code; got != 404 {
			t.Fatalf("legacy got %d", got)
		}
	})
	t.Run("index failure takes precedence over stale cursor", func(t *testing.T) {
		page := get(handler(host, nil, indexedReader(t, dir)), "")
		var first struct{ NextCursor string }
		if err := json.Unmarshal(page.Body.Bytes(), &first); err != nil || first.NextCursor == "" {
			t.Fatalf("missing first page cursor: %v", err)
		}
		query := "cursor=" + url.QueryEscape(first.NextCursor)
		idx := startIndex(filepath.Join(t.TempDir(), "invalid.jsonl"))
		<-idx.done
		failed := handler(host, nil, &sessionReader{dir: dir, index: idx})
		for _, q := range []string{"", query} {
			w := get(failed, q)
			if w.Code != 503 || strings.Contains(w.Body.String(), "invalid.jsonl") {
				t.Errorf("expected sanitized 503 with cursor=%t, got %d", q != "", w.Code)
			}
		}
		restarted := handler(host, nil, indexedReader(t, dir))
		if w := get(restarted, query); w.Code != 200 {
			t.Errorf("unchanged list after restart got %d", w.Code)
		}
		changed := handler(host, nil, indexedReader(t, t.TempDir()))
		if w := get(changed, query); w.Code != 409 {
			t.Errorf("changed list after restart got %d", w.Code)
		}
	})
	t.Run("pages without prior calls", func(t *testing.T) {
		h := handler(host, nil, indexedReader(t, dir))
		project := keysForSession("codex", "/sample/shop", "").ProjectID
		other := keysForSession("codex", "/other/shop", "").ProjectID
		cursor := ""
		var got []string
		for n, size := range []int{25, 25, 1} {
			q := "projectId=" + project
			if cursor != "" {
				q += "&cursor=" + url.QueryEscape(cursor)
			}
			w := get(h, q)
			if w.Code != 200 {
				t.Fatalf("page %d got %d", n+1, w.Code)
			}
			var page struct {
				Items      []sessionKeys
				NextCursor json.RawMessage
			}
			if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || len(page.Items) != size {
				t.Fatalf("page %d size=%d err=%v", n+1, len(page.Items), err)
			}
			for _, row := range page.Items {
				if row.ProjectID != project {
					t.Fatal("project leak")
				}
				got = append(got, row.SessionKey)
			}
			if n == 2 {
				if string(page.NextCursor) != "null" {
					t.Fatal("missing explicit final null")
				}
			} else {
				if err := json.Unmarshal(page.NextCursor, &cursor); err != nil || cursor == "" || string(page.NextCursor) == "null" {
					t.Fatal("missing cursor")
				}
				if code := get(h, "projectId="+other+"&cursor="+url.QueryEscape(cursor)).Code; code < 400 || code >= 500 {
					t.Fatalf("cross-project cursor got %d", code)
				}
			}
		}
		if !slices.Equal(got, want) {
			t.Fatal("unstable order, duplicates or omissions")
		}
	})
	t.Run("scope and limits", func(t *testing.T) {
		h := handler(host, nil, indexedReader(t, dir))
		for _, query := range []string{"limit=0", "limit=-1", "limit=101", "limit=abc", "cursor=bad", "projectId=a&projectId=b"} {
			if w := get(h, query); w.Code != 400 {
				t.Fatalf("%s got %d", query, w.Code)
			}
		}
		w := get(h, "limit=100")
		var page struct {
			Items    []sessionKeys
			Projects map[string]string
		}
		if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || len(page.Items) != 52 || len(page.Projects) != 2 || strings.Contains(w.Body.String(), "/sample/") {
			t.Fatalf("list metadata %v, %d rows", err, len(page.Items))
		}
		key := want[0]
		for _, root := range []string{"/sample/shop", "/other/shop"} {
			project := keysForSession("codex", root, "").ProjectID
			res := httptest.NewRecorder()
			h.ServeHTTP(res, httptest.NewRequest("GET", "http://"+host+"/api/sessions/"+key+"/snapshot?projectId="+project, nil))
			if root == "/other/shop" {
				if res.Code != 404 {
					t.Fatalf("cross-project detail got %d", res.Code)
				}
				continue
			}
			var snap sessionSnapshot
			if err := json.Unmarshal(res.Body.Bytes(), &snap); err != nil || len(snap.Calls) != 1 || snap.Calls[0].SessionKey != key {
				t.Fatalf("scoped detail %d %v", res.Code, err)
			}
		}
	})
}

func TestSessionOrderTracksCompletionOnRefreshAndRestart(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "a.jsonl")
	other := strings.NewReplacer("test-1", "test-2", "00:00:01", "00:00:30").Replace(start)
	if err := os.WriteFile(log, []byte(start), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.jsonl"), []byte(other), 0600); err != nil {
		t.Fatal(err)
	}
	s := indexedReader(t, dir)
	first := func(r *sessionReader, want string) {
		t.Helper()
		if _, err := r.snapshot(t.Context()); err != nil {
			t.Fatal(err)
		}
		if len(r.listing.rows) != 2 || r.listing.rows[0].Session != want {
			t.Fatalf("want %s first, got %+v", want, r.listing.rows)
		}
	}
	first(s, "test-2")
	const done = `{"timestamp":"2025-01-02T00:01:02Z","type":"response_item","payload":{"type":"function_call_output","call_id":"x","output":"Exit code: 0"}}` + "\n"
	if err := os.WriteFile(log, []byte(start+done), 0600); err != nil {
		t.Fatal(err)
	}
	first(s, "test-1")
	first(&sessionReader{dir: dir, index: s.index}, "test-1")
}
