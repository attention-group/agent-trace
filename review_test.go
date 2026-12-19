package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestPatchAccess(t *testing.T) {
	root := t.TempDir()
	filename := filepath.Join(root, "fixture.jsonl")
	data, err := os.ReadFile("demo/codex/rollout-example.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filename, data, 0600); err != nil {
		t.Fatal(err)
	}
	s := &sessionReader{dir: root}
	snap, err := s.snapshot(t.Context())
	if err != nil || len(snap.Calls) != 4 || len(snap.Context) != 8 {
		t.Fatalf("unexpected snapshot: %v", err)
	}
	raw, _ := json.Marshal(snap)
	for _, secret := range []string{"return user", "expect(login", "/sample/shop"} {
		if strings.Contains(string(raw), secret) {
			t.Fatal("default endpoint revealed patch contents or absolute path")
		}
	}
	edit := snap.Calls[2]
	if len(edit.Files) != 1 || edit.Files[0].Added != 1 || edit.Files[0].Removed != 1 || edit.Files[0].Path != "src/login.ts" || *edit.OK != 1 {
		t.Fatalf("wrong edit: %+v", edit)
	}
	if snap.Calls[1].Files[0].Action != "add" || !snap.Context[5].Compacted {
		t.Fatal("missing new file or compaction")
	}
	const addr = "127.0.0.1:19529"
	h := handler(addr, nil, s)
	request := func(header bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "http://"+addr+"/api/changes/"+strconv.FormatInt(edit.ID, 10)+"/0", nil)
		if header {
			req.Header.Set("X-Agent-Trace", "view-diff")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	if request(false).Code != 403 {
		t.Fatal("missing header allowed")
	}
	w := request(true)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "+return user") || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("expected verified diff")
	}
	if err = os.WriteFile(filename, []byte(strings.ReplaceAll(string(data), "return user", "return xxxx")), 0600); err != nil {
		t.Fatal(err)
	}
	if request(true).Code != 409 {
		t.Fatal("changed record was accepted")
	}
}

func TestProposedChanges(t *testing.T) {
	r := rollout{session: "example", project: "demo", records: map[string]*Call{}}
	var seq int64
	input := "*** Begin Patch\n*** Update File: old.go\n*** Move to: sub/new.go\n@@\n-old\n+new\n*** Delete File: /elsewhere/secret/path/file.go\n*** End Patch"
	args, _ := json.Marshal(map[string]string{"patch": input})
	line, _ := json.Marshal(map[string]any{"timestamp": "2026-01-01T00:00:00Z", "type": "response_item", "payload": map[string]string{"name": "apply_patch", "type": "function_call", "call_id": "edit", "arguments": string(args)}})
	if !r.consume(line, &seq) {
		t.Fatal("bad proposed patch")
	}
	c := r.records["edit"]
	if !c.Pending || len(c.Files) != 2 || c.Files[0].Action != "move" || c.Files[0].MoveTo != "sub/new.go" || c.Files[1].Path != "file.go" || c.Files[1].HasDiff {
		t.Fatal("wrong proposal")
	}
	r.consume([]byte(`{"type":"event_msg","payload":{"type":"patch_apply_end","success":false,"call_id":"edit"}}`), &seq)
	if c.Pending || *c.OK != 0 || len(c.Files) != 2 {
		t.Fatal("failed edit counted as success or patch lost")
	}
}

func TestContextTracksOnlySingleRequestInput(t *testing.T) {
	r := rollout{session: "test", project: "demo"}
	var seq int64
	for _, entry := range []string{
		`"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":99999}}}`,
		`"type":"token_usage_record","payload":{"response_id":"r1","usage":{"input_tokens":120,"output_tokens":10}}`,
		`"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":120,"cached_input_tokens":90},"total_token_usage":{"total_tokens":130},"model_context_window":1000}}`,
		`"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":120},"total_token_usage":{"total_tokens":130}}}`,
		`"type":"compacted","payload":{}`,
		`"type":"event_msg","payload":{"type":"context_compacted"}`,
		`"type":"token_usage_record","payload":{"response_id":"r2","usage":{"input_tokens":20}}`,
		`"type":"token_usage_record","payload":{"response_id":"r2","usage":{"input_tokens":20}}`,
	} {
		if !r.consume([]byte(`{"timestamp":"2025-01-01T00:00:00Z",`+entry+"}"), &seq) {
			t.Fatal("invalid test record")
		}
	}
	p := r.history.points
	if len(p) != 3 || *p[0].Input != 120 || *p[0].Cached != 90 || *p[0].Output != 10 || !p[1].Compacted || *p[2].Input != 20 || p[2].Window != 1000 {
		t.Fatalf("bad points: %+v", p)
	}
}
