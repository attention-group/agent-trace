package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func indexedReader(t *testing.T, dir string) *sessionReader {
	t.Helper()
	i := startIndex(filepath.Join(t.TempDir(), "test.db"))
	<-i.done
	if i.err != nil {
		t.Fatal(i.err)
	}
	t.Cleanup(func() { i.db.Close() })
	return &sessionReader{dir: dir, index: i}
}

func TestImportRollbackAndRetry(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "fixture.jsonl")
	const message = `{"type":"response_item","payload":{"type":"message","content":"private"}}` + "\n"
	first := start + strings.Repeat(message, 96)
	second := `{"type":"response_item","timestamp":"2025-01-02T00:00:02Z","payload":{"type":"function_call_output","call_id":"x","output":"Exit code: 0"}}
{"type":"token_usage_record","timestamp":"2025-01-02T00:00:03Z","payload":{"response_id":"r","usage":{"input_tokens":42}}}
` + strings.Repeat(message, 48)
	if err := os.WriteFile(path, []byte(first+second), 0600); err != nil {
		t.Fatal(err)
	}
	s := indexedReader(t, dir)
	db := s.index.db
	// Inject the failure after all writes, including the cursor, but before COMMIT.
	_, err := db.Exec(`CREATE TEMP TABLE fault(enabled INTEGER);
		INSERT INTO fault VALUES(1);
		CREATE TEMP TRIGGER fail_batch AFTER UPDATE ON import_cursors
		WHEN (SELECT enabled FROM fault) BEGIN SELECT RAISE(ABORT, 'injected'); END;`)
	if err != nil {
		t.Fatal(err)
	}
	check := func(offset, points int, status string, want indexStatus) sessionSnapshot {
		t.Helper()
		snap, err := s.snapshot(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		progress := s.indexStatus()
		want.Enabled, want.Ready = true, true
		if progress != want || snap.Skipped != want.Skipped || len(snap.Context) != points || len(snap.Calls) != 1 ||
			snap.Calls[0].Pending != (status == "pending") || s.files[path].offset != int64(offset) {
			t.Fatalf("unexpected snapshot: %+v progress: %+v", snap, progress)
		}
		var rows, cursor, usage int
		var state string
		err = db.QueryRow(`SELECT (SELECT count(*) FROM events), byte_offset, (SELECT count(*) FROM token_usage),
			(SELECT status FROM tool_calls) FROM import_cursors`).Scan(&rows, &cursor, &usage, &state)
		if err != nil || rows != want.Committed || cursor != offset || usage != points || state != status {
			t.Fatalf("events=%d cursor=%d usage=%d state=%s err=%v", rows, cursor, usage, state, err)
		}
		return snap
	}
	check(len(first), 0, "pending", indexStatus{Committed: 100, Retryable: true})
	if _, err := db.Exec("UPDATE fault SET enabled=0"); err != nil {
		t.Fatal(err)
	}
	got := check(len(first+second), 1, "success", indexStatus{Committed: 150})
	fresh, err := indexedReader(t, dir).snapshot(t.Context())
	if err != nil || !reflect.DeepEqual(got, fresh) {
		t.Fatalf("retry differs from fresh scan: %+v vs %+v, %v", got, fresh, err)
	}
	// A rolled-back bad line must not be counted until retry. Leave the
	// next event incomplete, then complete it and refresh twice.
	appendLog := func(text string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteString(text); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec("UPDATE fault SET enabled=1"); err != nil {
		t.Fatal(err)
	}
	appendLog("bad\n" + message[:30])
	check(len(first+second), 1, "success", indexStatus{Committed: 150, Retryable: true})
	if _, err := db.Exec("UPDATE fault SET enabled=0"); err != nil {
		t.Fatal(err)
	}
	end := len(first + second + "bad\n")
	check(end, 1, "success", indexStatus{Committed: 150, Skipped: 1, Partial: 1})
	appendLog(message[30:])
	for range 2 {
		check(end+len(message), 1, "success", indexStatus{Committed: 151, Skipped: 1})
	}
}

func TestImportReusedCallAfterReplacement(t *testing.T) {
	const output = `{"type":"response_item","timestamp":"2025-01-02T00:00:02Z","payload":{"type":"function_call_output","call_id":"x","output":"Exit code: 0"}}` + "\n"
	for _, scenario := range []string{"pending", "finished", "completed copy"} {
		dir := t.TempDir()
		path := filepath.Join(dir, "fixture.jsonl")
		write := func(text string) {
			t.Helper()
			if err := os.WriteFile(path, []byte(text), 0600); err != nil {
				t.Fatal(err)
			}
		}
		read := func(s *sessionReader) string {
			t.Helper()
			snap, err := s.snapshot(t.Context())
			if err != nil || s.indexStatus().Retryable || len(snap.Calls) != 1 {
				t.Fatalf("scan: %+v, %v", snap, err)
			}
			var row string
			err = s.index.db.QueryRow(`SELECT json_array(call_key,session_key,call_id,tool,
				started_ms,ended_ms,status,duration_ms,output_bytes) FROM tool_calls`).Scan(&row)
			if err != nil {
				t.Fatal(err)
			}
			return row
		}
		s := indexedReader(t, dir)
		write(start + output + `{"type":"turn_context"}` + "\n")
		if scenario == "completed copy" {
			if err := os.WriteFile(filepath.Join(dir, "copy.jsonl"), []byte(start+output), 0600); err != nil {
				t.Fatal(err)
			}
		}
		read(s)
		changed := strings.NewReplacer("exec_command", "apply_patch", "2025-01-02", "2025-01-03").Replace(start)
		if scenario == "finished" {
			changed += strings.Replace(output, "2025-01-02", "2025-01-03", 1)
		}
		write(changed)
		if got, want := read(s), read(indexedReader(t, dir)); got != want {
			t.Errorf("%s: got %s, want %s", scenario, got, want)
		}
	}
}

func TestImportInvalidDurationDoesNotBlockCursor(t *testing.T) {
	for _, input := range []string{
		`{"secs":-1}`, `{"nanos":-1}`, `{"nanos":1000000000}`,
		`{"secs":9223372036854776}`, `{"secs":9223372036854775,"nanos":807000000}`,
	} {
		t.Run(input, func(t *testing.T) {
			dir := t.TempDir()
			line := `{"type":"event_msg","payload":{"type":"item_completed","item":{"id":"x","status":"completed","duration":` + input + `}}}` + "\n"
			data := start + line + strings.Repeat("{\"type\":\"message\"}\n", batchLines) +
				`{"timestamp":"2025-01-02T00:00:04Z","type":"response_item","payload":{"type":"function_call","name":"read","call_id":"y"}}` + "\n"
			if err := os.WriteFile(filepath.Join(dir, "test.jsonl"), []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			s := indexedReader(t, dir)
			snap, err := s.snapshot(t.Context())
			if err != nil || s.indexStatus().Retryable || len(snap.Calls) != 2 {
				t.Fatalf("invalid duration blocked import: %v %+v", err, s.indexStatus())
			}
			c := snap.Calls[1]
			if c.Duration != nil || c.OK == nil || *c.OK != 1 {
				t.Fatalf("should retain success without a fabricated duration: %+v", c)
			}
		})
	}
}
