package main

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestIndexedPatchBoundaries(t *testing.T) {
	data, err := os.ReadFile("demo/codex/rollout-example.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	marker, _ := json.Marshal("+expect(login(null)).toBeNull();\n")
	if bytes.Count(data, marker) != 1 {
		t.Fatal("expected one patch-2 in demo")
	}
	const limit = 64 << 10
	for _, tc := range []struct {
		name, patch, want string
		truncated         bool
	}{
		{"exact", strings.Repeat("a", limit-3) + "界", strings.Repeat("a", limit-3) + "界", false},
		{"split-utf8", strings.Repeat("a", limit-1) + "界", strings.Repeat("a", limit-1), true},
		{"401-lines", strings.Repeat("+a\n", 400) + "secret", strings.TrimSuffix(strings.Repeat("+a\n", 400), "\n"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "log.jsonl")
			patch, err := json.Marshal(tc.patch)
			if err != nil {
				t.Fatal(err)
			}
			fixture := bytes.Replace(data, marker, patch, 1)
			if err := os.WriteFile(path, fixture, 0600); err != nil {
				t.Fatal(err)
			}
			reader := indexedReader(t, dir)
			snap, err := reader.snapshot(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			var id int64
			for _, c := range snap.Calls {
				if len(c.Files) > 0 && c.Files[0].Path == "tests/login.test.ts" {
					id = c.ID
				}
			}
			if id == 0 {
				t.Fatal("missing patch-2")
			}
			const addr = "127.0.0.1:19529"
			h := handler(addr, nil, reader)
			post := func() *httptest.ResponseRecorder {
				req := httptest.NewRequest("POST", "http://"+addr+"/api/changes/"+strconv.FormatInt(id, 10)+"/0", nil)
				req.Header.Set("X-Agent-Trace", "view-diff")
				w := httptest.NewRecorder()
				h.ServeHTTP(w, req)
				if w.Header().Get("Cache-Control") != "no-store" {
					t.Fatal("cacheable patch response")
				}
				return w
			}
			w := post()
			var got struct {
				Diff      string
				Truncated bool
			}
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil {
				t.Fatalf("patch response %d", w.Code)
			}
			if got.Diff != tc.want || got.Truncated != tc.truncated {
				t.Errorf("got %d bytes (replacement=%t) truncated=%t; want %d bytes truncated=%t", len(got.Diff), strings.ContainsRune(got.Diff, '\uFFFD'), got.Truncated, len(tc.want), tc.truncated)
			}
			modified := bytes.Replace(fixture, patch, bytes.Replace(patch, []byte("a"), []byte("z"), 1), 1)
			if bytes.Equal(fixture, modified) || len(fixture) != len(modified) {
				t.Fatal("invalid rewrite fixture")
			}
			if err := os.WriteFile(path, modified, 0600); err != nil {
				t.Fatal(err)
			}
			if w := post(); w.Code != 409 || strings.Contains(w.Body.String(), "secret") || strings.Contains(w.Body.String(), tc.want) {
				t.Fatalf("stale response %d", w.Code)
			}
		})
	}
}
