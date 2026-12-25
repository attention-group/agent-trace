package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const start = `{"type":"session_meta","payload":{"id":"test-1","cwd":"/private/project"}}
{"type":"turn_context","payload":{"turn_id":"turn-a"}}
{"type":"response_item","payload":{"type":"message","content":"private prompt"}}
{"timestamp":"2025-01-02T00:00:01Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"x","arguments":"private command"}}
`

func TestSessionDirectory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("CODEX_HOME", "")
	dir, err := sessionDir("")
	if err != nil || dir != filepath.Join(home, ".codex", "sessions") {
		t.Fatal("wrong default")
	}
	t.Setenv("CODEX_HOME", home)
	dir, err = sessionDir("")
	if err != nil || dir != filepath.Join(home, "sessions") {
		t.Fatal("wrong CODEX_HOME")
	}
	dir, err = sessionDir("fixture")
	if err != nil || dir != "fixture" {
		t.Fatal("ignored explicit directory")
	}
}

func TestSessionRefresh(t *testing.T) {
	dir := t.TempDir()
	nested := filepath.Join(dir, "2025", "01", "02")
	if err := os.MkdirAll(nested, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(nested, "rollout-a.jsonl")
	reader := &sessionReader{dir: dir}
	const addr = "127.0.0.1:19528"
	h := handler(addr, nil, reader)
	read := func() sessionSnapshot {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "http://"+addr+"/api/calls", nil))
		if w.Code != 200 || strings.Contains(w.Body.String(), "private") {
			t.Fatal("bad response or sensitive content exposed")
		}
		var data sessionSnapshot
		if err := json.Unmarshal(w.Body.Bytes(), &data); err != nil {
			t.Fatal(err)
		}
		if data.Source != "codex" || data.Demo || data.Calls == nil {
			t.Fatal("expected Codex snapshot")
		}
		return data
	}
	if len(read().Calls) != 0 {
		t.Fatal("empty directory must not fall back to demo")
	}
	write := func(path, text string, mode int) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|mode, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.WriteString(text); err != nil {
			t.Fatal(err)
		}
		if err = f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	const other = `{"timestamp":"2025-01-02T00:00:02Z","type":"response_item","payload":{"type":"custom_tool_call","call_id":"y","name":"apply_patch","input":"private patch"}}
{"timestamp":"2025-01-02T00:00:03Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"y","output":[{"type":"input_text","text":"你好"}]}}
{"type":"event_msg","payload":{"type":"item_completed","item":{"id":"y","status":"completed","duration":{"secs":0,"nanos":9000000}}}}
`
	const tail = `{"timestamp":"2025-01-02T00:00:04Z","type":"response_item","payload":{"type":"function_call_output","call_id":"x","output":"Exit code: 1\nprivate output"}}
`
	write(file, start+other+tail[:30], os.O_TRUNC)
	first := read().Calls
	if len(first) != 2 || !first[1].Pending || first[1].OK != nil || first[0].Pending || *first[0].Output != 6 || *first[0].Duration != 9 || *first[0].OK != 1 {
		t.Fatalf("bad calls: %+v", first)
	}
	if reader.files[file].offset != int64(len(start+other)) {
		t.Fatal("advanced over partial line")
	}
	write(file, tail[30:]+"bad line\n", os.O_APPEND)
	second := read()
	if len(second.Calls) != 2 || second.Skipped != 1 {
		t.Fatal("bad refresh")
	}
	c := second.Calls[1]
	if c.ID != first[1].ID || c.Project != "project" || c.Turn != 1 || c.Pending || *c.Exit != 1 || *c.OK != 0 || *c.Duration != 3000 {
		t.Fatalf("bad pair: %+v", c)
	}
	if len(read().Calls) != 2 {
		t.Fatal("refresh duplicated calls")
	}
	write(filepath.Join(dir, "copy.jsonl"), start, os.O_TRUNC)
	write(filepath.Join(dir, "other.jsonl"), strings.Replace(start, "test-1", "test-2", 1), os.O_TRUNC)
	if len(read().Calls) != 3 {
		t.Fatal("dedupe must be scoped by session")
	}
	write(file, "", os.O_TRUNC)
	if len(read().Calls) != 2 {
		t.Fatal("truncate retained stale calls")
	}
	if err := os.Remove(filepath.Join(dir, "copy.jsonl")); err != nil {
		t.Fatal(err)
	}
	if len(read().Calls) != 1 {
		t.Fatal("removed file retained")
	}
}

func TestProjectScopedSnapshot(t *testing.T) {
	dir := t.TempDir()
	const point = `{"timestamp":"2025-01-02T00:00:02Z","type":"token_usage_record","payload":{"usage":{"input_tokens":17}}}
`
	for name, data := range map[string]string{
		"a": start + point, "copy": start + point,
		"b": strings.Replace(start, "/private/", "/other/", 1) + point,
	} {
		if err := os.WriteFile(filepath.Join(dir, name+".jsonl"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	s := &sessionReader{dir: dir}
	snap, err := s.snapshot(t.Context())
	if err != nil || len(snap.Calls) != 2 || len(snap.Context) != 2 {
		t.Fatalf("expected one call and observation per project: %+v, %v", snap, err)
	}
	a, b := snap.Calls[0], snap.Calls[1]
	if a.ProjectID == b.ProjectID || a.SessionKey == b.SessionKey || a.CallKey == b.CallKey {
		t.Fatal("stable keys collided across projects")
	}
	for _, point := range snap.Context {
		if point.sessionKeys != a.sessionKeys && point.sessionKeys != b.sessionKeys {
			t.Fatal("observation missing its session")
		}
	}
}

func TestProjectKeySeparators(t *testing.T) {
	key := func(root string) sessionKeys { return keysForSession("codex", root, "same") }
	for _, root := range []string{"/one/shop/", "/one/shop//", `\one\shop\\`} {
		if key(root) != key("/one/shop") {
			t.Errorf("different keys for %q", root)
		}
	}
	if key("///") != key("/") || key("/") == key("") {
		t.Fatal("root must remain distinct from an unspecified project")
	}
}

func TestKeysIgnoreScanOrder(t *testing.T) {
	read := func(name string) Call {
		t.Helper()
		dir := t.TempDir()
		for file, data := range map[string]string{
			name: start, "z": start, "m": strings.Replace(start, "test-1", "other", 1),
		} {
			if err := os.WriteFile(filepath.Join(dir, file+".jsonl"), []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
		}
		snap, err := (&sessionReader{dir: dir}).snapshot(t.Context())
		if err != nil || len(snap.Calls) != 2 {
			t.Fatalf("expected two distinct calls: %+v, %v", snap, err)
		}
		for _, c := range snap.Calls {
			if c.Session == "test-1" {
				return c
			}
		}
		t.Fatal("missing test-1")
		return Call{}
	}
	a, b := read("a"), read("n")
	if a.ID == b.ID || a.sessionKeys != b.sessionKeys || a.CallKey != b.CallKey {
		t.Fatal("only the numeric ID should change with scan order")
	}
}

func TestMissingCallID(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "missing.jsonl")
	const output = `{"type":"response_item","payload":{"type":"function_call_output","output":"ignored"}}
`
	const patch = `{"type":"event_msg","payload":{"type":"patch_apply_end","success":true}}
`
	prefix := start + strings.Repeat(output, 1000)
	if err := os.WriteFile(path, []byte(prefix+patch), 0600); err != nil {
		t.Fatal(err)
	}
	s := &sessionReader{dir: dir}
	for range 2 {
		snap, err := s.snapshot(t.Context())
		if err != nil || snap.Skipped != 0 || len(snap.Calls) != 1 || !snap.Calls[0].Pending {
			t.Fatalf("unpaired records changed the snapshot: %+v, %v", snap, err)
		}
		if r := s.files[path]; r.unpairedCount != 1001 || r.lastUnpairedOffset != int64(len(prefix)) {
			t.Fatal("expected the count and last source offset to survive refresh")
		}
	}
}

func TestResultEvidence(t *testing.T) {
	for _, text := range []string{"Process exited with code 2\n", `{"metadata":{"exit_code":2}}`, `{"exit_code":2}`} {
		c := Call{Kind: "cmd"}
		c.result(text)
		if c.Exit == nil || *c.Exit != 2 || *c.OK != 0 {
			t.Fatal("missing exit status")
		}
	}
	c := Call{Pending: true}
	c.completeOutput(json.RawMessage(`"response text"`))
	if c.Pending || c.OK != nil {
		t.Fatal("plain output is not evidence of success")
	}
}
