package main

import (
	"os"
	"path/filepath"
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
	check := func(count, offset, points int, status string, retry bool) {
		t.Helper()
		snap, err := s.snapshot(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		progress := s.indexStatus()
		if progress.Committed != count || progress.Retryable != retry || progress.Skipped != 0 ||
			len(snap.Context) != points || len(snap.Calls) != 1 || snap.Calls[0].Pending != retry || s.files[path].offset != int64(offset) {
			t.Fatalf("unexpected snapshot: %+v progress: %+v", snap, progress)
		}
		var rows, cursor, usage int
		var state string
		err = db.QueryRow(`SELECT (SELECT count(*) FROM events), byte_offset, (SELECT count(*) FROM token_usage),
			(SELECT status FROM tool_calls) FROM import_cursors`).Scan(&rows, &cursor, &usage, &state)
		if err != nil || rows != count || cursor != offset || usage != points || state != status {
			t.Fatalf("events=%d cursor=%d usage=%d state=%s err=%v", rows, cursor, usage, state, err)
		}
	}
	check(100, len(first), 0, "pending", true)
	if _, err := db.Exec("UPDATE fault SET enabled=0"); err != nil {
		t.Fatal(err)
	}
	check(150, len(first+second), 1, "success", false)
	check(150, len(first+second), 1, "success", false)
}
