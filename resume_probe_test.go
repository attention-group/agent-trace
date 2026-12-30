package main

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestD04Restart(t *testing.T) {
	for _, name := range []string{"append", "append_after_resume", "same_length_replacement"} {
		t.Run(name, func(t *testing.T) {
			replace := name == "same_length_replacement"
			dir := t.TempDir()
			file := filepath.Join(dir, "fixture.jsonl")
			dbpath := filepath.Join(t.TempDir(), "trace.db")
			scan := func() (*sessionReader, sessionSnapshot) {
				i := startIndex(dbpath)
				<-i.done
				if i.err != nil {
					t.Fatal(i.err)
				}
				s := &sessionReader{dir: dir, index: i}
				snap, err := s.snapshot(t.Context())
				if err != nil || s.indexStatus().Retryable {
					t.Fatalf("scan failed: %v %+v", err, s.indexStatus())
				}
				return s, snap
			}
			if err := os.WriteFile(file, []byte(start), 0600); err != nil {
				t.Fatal(err)
			}
			first, snap := scan()
			if len(snap.Calls) != 1 || !snap.Calls[0].Pending {
				t.Fatal("need a pending call")
			}
			if err := first.index.db.Close(); err != nil {
				t.Fatal(err)
			}
			var second *sessionReader
			var after sessionSnapshot
			if name == "append_after_resume" {
				second, after = scan()
				defer second.index.db.Close()
				if second.indexStatus().Resumed != 1 || len(after.Calls) != 1 || !after.Calls[0].Pending {
					t.Fatal("pending call was not restored before appending its result")
				}
			}
			if replace {
				changed := strings.Replace(start, "test-1", "test-2", 1)
				if err := os.WriteFile(file, []byte(changed), 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				f, err := os.OpenFile(file, os.O_APPEND|os.O_WRONLY, 0600)
				if err != nil {
					t.Fatal(err)
				}
				_, err = f.WriteString(`{"type":"response_item","timestamp":"2025-01-02T00:00:02Z","payload":{"type":"function_call_output","call_id":"x","output":"Exit code: 0"}}` + "\n")
				if err != nil {
					t.Fatal(err)
				}
				if err := f.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if second == nil {
				second, after = scan()
				defer second.index.db.Close()
				progress := second.indexStatus()
				if (progress.Rebuilt == 1) != replace || (progress.Resumed == 1) == replace {
					t.Fatalf("unexpected restart status: %+v", progress)
				}
			} else {
				var err error
				after, err = second.snapshot(t.Context())
				if err != nil || second.indexStatus().Retryable {
					t.Fatalf("append after resume: %v %+v", err, second.indexStatus())
				}
			}
			if len(after.Calls) != 1 {
				t.Fatalf("unexpected call count %d", len(after.Calls))
			}
			c := after.Calls[0]
			if replace {
				if c.Session != "test-2" {
					t.Fatal("stale session")
				}
				var n int
				err := second.index.db.QueryRow(`SELECT count(*) FROM events e JOIN import_cursors i USING(source_id,generation) WHERE e.session_key=?`, c.SessionKey).Scan(&n)
				if err != nil || n != 4 {
					t.Fatalf("current generation has %d/4 events for replacement session: %v", n, err)
				}
			} else {
				var n int
				err := second.index.db.QueryRow(`SELECT count(*) FROM tool_calls WHERE call_key=? AND status='success'`, snap.Calls[0].CallKey).Scan(&n)
				if err != nil || n != 1 || c.Pending || c.CallKey != snap.Calls[0].CallKey || c.Turn != 1 || c.Duration == nil || *c.Duration != 1000 {
					t.Fatalf("expected one completed call: %d, %v", n, err)
				}
			}
		})
	}
}

// Compare the new database with a fresh scan, including rows read through
// the current cursor and call metadata keyed independently of events.
func TestD04RebuildMatchesFresh(t *testing.T) {
	const usage = `{"type":"token_usage_record","timestamp":"2025-01-02T00:00:02Z","payload":{"usage":{"input_tokens":42}}}` + "\n"
	const old = start + usage
	for name, data := range map[string]string{
		"changed_usage":          strings.Replace(old, "42", "73", 1),
		"changed_call":           strings.Replace(old, "exec_command", "another_tool", 1),
		"rewritten_and_appended": strings.Replace(old, "test-1", "test-2", 1) + usage,
		"shorter":                start,
		"empty":                  "",
		"only_tail":              `{"type":"session_meta"`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "a.jsonl")
			write := func(file, data string) {
				t.Helper()
				if err := os.WriteFile(file, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			write(path, old)
			// Another session in the same project must survive the rebuild.
			write(filepath.Join(dir, "b.jsonl"), strings.Replace(old, "test-1", "other1", 1))
			dbpath := filepath.Join(t.TempDir(), "checkpoint.db")
			scan := func(dbpath string) (string, int64) {
				t.Helper()
				i := startIndex(dbpath)
				<-i.done
				if i.err != nil {
					t.Fatal(i.err)
				}
				defer i.db.Close()
				s := &sessionReader{dir: dir, index: i}
				if _, err := s.snapshot(t.Context()); err != nil || s.indexStatus().Retryable {
					t.Fatalf("scan: %v %+v", err, s.indexStatus())
				}
				var out string
				for _, q := range []string{
					"SELECT * FROM projects ORDER BY project_id",
					"SELECT * FROM sessions ORDER BY session_key",
					"SELECT * FROM tool_calls ORDER BY call_key",
					`SELECT e.session_key,e.source_id,e.byte_offset,e.kind,e.at_ms,u.source,u.input_tokens,u.cached_tokens,u.output_tokens,u.window_tokens,u.compacted
					 FROM events e LEFT JOIN token_usage u ON u.event_seq=e.seq ORDER BY e.source_id,e.byte_offset`,
				} {
					rows, err := i.db.Query(q)
					if err != nil {
						t.Fatal(err)
					}
					cols, err := rows.Columns()
					if err != nil {
						t.Fatal(err)
					}
					values := make([]any, len(cols))
					ptrs := make([]any, len(cols))
					for j := range values {
						ptrs[j] = &values[j]
					}
					for rows.Next() {
						if err := rows.Scan(ptrs...); err != nil {
							t.Fatal(err)
						}
						out += mustJSON(t, values)
					}
					if err := rows.Err(); err != nil {
						t.Fatal(err)
					}
					rows.Close()
				}
				if s.files[filepath.Join(dir, "b.jsonl")].generation != 0 {
					t.Fatal("unrelated source was rebuilt")
				}
				return out, s.files[path].generation
			}
			scan(dbpath)
			write(path, data)
			got, gen := scan(dbpath)
			want, _ := scan(filepath.Join(t.TempDir(), "fresh.db"))
			if gen != 1 || got != want {
				t.Fatalf("generation %d differs from clean scan: %s vs %s", gen, got, want)
			}
			again, next := scan(dbpath)
			if next != gen || again != got {
				t.Fatal("unchanged restart rebuilt the same source again")
			}
		})
	}
}

func TestD04ReplacementRollback(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.jsonl")
	if err := os.WriteFile(path, []byte(start), 0600); err != nil {
		t.Fatal(err)
	}
	s := indexedReader(t, dir)
	if _, err := s.snapshot(t.Context()); err != nil {
		t.Fatal(err)
	}
	db := s.index.db
	_, err := db.Exec(`CREATE TEMP TABLE fault(enabled INTEGER); INSERT INTO fault VALUES(1);
	    CREATE TEMP TRIGGER fail_rebuild BEFORE UPDATE ON source_fingerprints
	    WHEN (SELECT enabled FROM fault) BEGIN SELECT RAISE(ABORT,'injected'); END;`)
	if err != nil {
		t.Fatal(err)
	}
	// Keep a warm reader and a cold reader on the same failed transaction.
	// Grow the file too, so the reader must detect a changed prefix.
	if err := os.WriteFile(path, []byte(strings.Replace(start, "test-1", "test-2", 1)+"bad\n"), 0600); err != nil {
		t.Fatal(err)
	}
	old := keysForSession("codex", "/private/project", "test-1")
	cold := &sessionReader{dir: dir, index: s.index}
	if _, err := cold.snapshot(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := cold.readSession(t.Context(), old.ProjectID, old.SessionKey); !errors.Is(err, errIndexUnavailable) {
		t.Errorf("cold failure should be retryable, got %v", err)
	}
	for n, expected := range []string{"test-1", "test-2"} {
		snap, err := s.snapshot(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		status := s.indexStatus()
		if status.Retryable != (n == 0) || status.Committed != 4 || status.Skipped != n || status.Rebuilt != n ||
			len(snap.Calls) != 1 || snap.Calls[0].Session != expected {
			t.Errorf("snapshot calls=%d, progress=%+v, want %s", len(snap.Calls), status, expected)
		}
		keys := keysForSession("codex", "/private/project", expected)
		calls, _, err := s.readSession(t.Context(), keys.ProjectID, keys.SessionKey)
		if err != nil || len(calls) != 1 || calls[0].Session != expected {
			t.Errorf("published calls=%d, want %s: %v", len(calls), expected, err)
		}
		var count int
		err = db.QueryRow(`SELECT count(*) FROM events JOIN import_cursors USING(source_id,generation) JOIN sessions USING(session_key) WHERE session_id=? AND generation=?`, expected, n).Scan(&count)
		if err != nil || count != 4 {
			t.Fatalf("expected 4 events for %s, got %d: %v", expected, count, err)
		}
		if _, err := db.Exec("UPDATE fault SET enabled=0"); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := s.readSession(t.Context(), old.ProjectID, old.SessionKey); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("old session still available after rebuild: %v", err)
	}
}

func TestD04LegacyCursorAndLongTail(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "source.jsonl")
	absolute, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	source := stableKey("source", filepath.ToSlash(absolute))
	dbpath := filepath.Join(t.TempDir(), "v1.db")
	db, err := openSQLite(dbpath, "mode=rwc")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(indexSchema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO import_cursors VALUES(?,3,?)", source, len(start)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO events(source_id,generation,byte_offset,kind) VALUES(?,3,0,'obsolete')", source); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	data := start + `{"type":"response_item","payload":{"type":"message","content":"` + strings.Repeat("a", 70000) + `"}}`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	for k := 0; k < 3; k++ {
		if k == 1 {
			if err := os.WriteFile(path, []byte(data+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		i := startIndex(dbpath)
		<-i.done
		if i.err != nil {
			t.Fatal(i.err)
		}
		s := &sessionReader{dir: dir, index: i}
		if _, err := s.snapshot(t.Context()); err != nil {
			t.Fatal(err)
		}
		p := s.indexStatus()
		if p.Retryable || s.files[path].generation != 4 || p.Committed != 4+min(k, 1) || p.Partial != 1-min(k, 1) {
			t.Fatalf("restart %d: %+v, gen=%d", k, p, s.files[path].generation)
		}
		var count int
		if err := i.db.QueryRow("SELECT count(*) FROM events").Scan(&count); err != nil || count != p.Committed {
			t.Fatalf("rows=%d: %v", count, err)
		}
		if err := i.db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestD04RemovedCall(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.jsonl")
	s := indexedReader(t, dir)
	for _, data := range []string{start, strings.Split(start, "{\"timestamp\"")[0]} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		snap, err := s.snapshot(t.Context())
		if err != nil || s.indexStatus().Retryable {
			t.Fatalf("scan failed %v %+v", err, s.indexStatus())
		}
		want := 0
		if data == start {
			want = 1
		}
		var n int
		if err := s.index.db.QueryRow("SELECT count(*) FROM tool_calls").Scan(&n); err != nil {
			t.Fatal(err)
		}
		if len(snap.Calls) != want || n != want {
			t.Fatalf("want %d calls, snapshot=%d, tool_calls=%d", want, len(snap.Calls), n)
		}
	}
}

func TestD04SharedSourceReplacement(t *testing.T) {
	dir := t.TempDir()
	s := indexedReader(t, dir)
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name+".jsonl"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const output = `{"timestamp":"2025-01-02T00:00:02Z","type":"response_item","payload":{"type":"function_call_output","call_id":"x","output":"Exit code: 0"}}` + "\n"
	write("a", start+output)
	write("b", start)
	if _, err := s.snapshot(t.Context()); err != nil {
		t.Fatal(err)
	}
	write("a", strings.Replace(start, "test-1", "test-2", 1))
	s = &sessionReader{dir: dir, index: s.index}
	snap, err := s.snapshot(t.Context())
	if err != nil || s.indexStatus().Retryable || len(snap.Calls) != 2 {
		t.Fatalf("rescan: %v %+v", err, snap)
	}
	for _, c := range snap.Calls {
		var status string
		if err := s.index.db.QueryRow("SELECT status FROM tool_calls WHERE call_key=?", c.CallKey).Scan(&status); err != nil || status != "pending" || !c.Pending {
			t.Fatalf("session %s should have a pending call, got %q, %v", c.Session, status, err)
		}
	}
}

func TestD04RewriteAndGrow(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.jsonl")
	s := indexedReader(t, dir)
	for i, data := range []string{start, strings.Replace(start, "test-1", "test-2", 1) + "{}\n"} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		snap, err := s.snapshot(t.Context())
		if err != nil || len(snap.Calls) != 1 || snap.Calls[0].Session != []string{"test-1", "test-2"}[i] {
			t.Fatalf("stale call after rewrite: %v %+v", err, snap.Calls)
		}
	}
}

func TestD04PatchLocationAfterRestart(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.jsonl")
	data, err := os.ReadFile("demo/codex/rollout-example.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	s := indexedReader(t, dir)
	scan := func(text string) int64 {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		snap, err := s.snapshot(t.Context())
		if err != nil || len(snap.Calls) != 4 {
			t.Fatalf("scan failed: %v", err)
		}
		return snap.Calls[2].ID
	}
	old := scan(string(data))
	s = &sessionReader{dir: dir, index: s.index}
	current := scan(strings.ReplaceAll(string(data), "return user", "return test"))
	if _, ok := s.readDiff(old, 0); ok {
		t.Fatal("old location returned a different patch")
	}
	if diff, ok := s.readDiff(current, 0); !ok || !strings.Contains(diff, "return test") {
		t.Fatal("new location unavailable")
	}
}

func TestD04SessionQuery(t *testing.T) {
	dir := t.TempDir()
	s := indexedReader(t, dir)
	if _, _, err := s.readSession(t.Context(), "", ""); !errors.Is(err, errIndexUnavailable) {
		t.Fatalf("unpublished index: %v", err)
	}
	data, err := os.ReadFile("demo/codex/rollout-example.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"a": string(data), "b": string(data), "other": strings.ReplaceAll(string(data), "/sample/shop", "/other/shop")} {
		if err := os.WriteFile(filepath.Join(dir, name+".jsonl"), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.snapshot(t.Context()); err != nil {
		t.Fatal(err)
	}
	keys := keysForSession("codex", "/sample/shop", "example-login")
	if _, _, err := s.readSession(t.Context(), keysForSession("codex", "/other/shop", "example-login").ProjectID, keys.SessionKey); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("cross-project read: %v", err)
	}
	for range 2 {
		calls, points, err := s.readSession(t.Context(), keys.ProjectID, keys.SessionKey)
		if err != nil || len(calls) != 4 || len(points) != 8 || calls[2].Files[0].Path != "src/login.ts" || *points[0].Input != 4200 || !points[5].Compacted || points[5].Turn != 2 {
			t.Fatalf("incorrect session: %v calls=%d points=%d", err, len(calls), len(points))
		}
		calls[2].Files[0].Path = "changed"
		*points[0].Input = 0
	}
}

func TestCommittedDiffWithPartialTail(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "log.jsonl")
	data, err := os.ReadFile("demo/codex/rollout-example.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	s := indexedReader(t, dir)
	var id int64
	for _, size := range []int{0, 65535, 65536, 70000} {
		if err := os.WriteFile(path, append(data, strings.Repeat("a", size)...), 0600); err != nil {
			t.Fatal(err)
		}
		snap, err := s.snapshot(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if size == 0 {
			for _, c := range snap.Calls {
				if len(c.Files) != 0 {
					id = c.ID
					break
				}
			}
		}
		if _, ok := s.readDiff(id, 0); !ok {
			t.Errorf("committed diff unavailable with %d pending bytes", size)
		}
	}
	// A real change in the committed prefix still invalidates the location.
	if err := os.WriteFile(path, []byte(strings.Replace(string(data), "example-login", "example-other", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.readDiff(id, 0); ok {
		t.Fatal("served a patch from a changed prefix")
	}
}

func TestRemovedSourceReelectsSurvivingCopy(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "completed.jsonl")
	const output = `{"timestamp":"2025-01-02T00:00:02Z","type":"response_item","payload":{"type":"function_call_output","call_id":"x","output":"Exit code: 0"}}` + "\n"
	if err := os.WriteFile(path, []byte(start+output), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pending.jsonl"), []byte(start), 0600); err != nil {
		t.Fatal(err)
	}
	s := indexedReader(t, dir)
	check := func(want string) {
		t.Helper()
		snap, err := s.snapshot(t.Context())
		if err != nil || len(snap.Calls) != 1 || snap.Calls[0].Pending != (want == "pending") {
			t.Fatalf("snapshot: %v %+v", err, snap)
		}
		var got string
		if err := s.index.db.QueryRow("SELECT status FROM tool_calls WHERE call_key=?", snap.Calls[0].CallKey).Scan(&got); err != nil || got != want {
			t.Fatalf("indexed call: want %q, got %q, err=%v", want, got, err)
		}
	}
	check("success")
	if err := os.Rename(path, path+".archived"); err != nil {
		t.Fatal(err)
	}
	// The surviving file also advances before cleanup fails. The next scan
	// must recover that commit rather than hash its suffix twice.
	if err := os.WriteFile(filepath.Join(dir, "pending.jsonl"), []byte(start+"{\"type\":\"message\"}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// Failure partway through cleanup must roll back and remain retryable.
	if _, err := s.index.db.Exec("CREATE TEMP TRIGGER fail_retire BEFORE DELETE ON source_fingerprints BEGIN SELECT RAISE(ABORT, 'test'); END;"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.snapshot(t.Context()); err == nil || !s.indexStatus().Retryable {
		t.Fatal("failed cleanup must allow retry")
	}
	var got string
	if err := s.index.db.QueryRow("SELECT status FROM tool_calls").Scan(&got); err != nil || got != "success" {
		t.Fatalf("partial cleanup: %q %v", got, err)
	}
	if _, err := s.index.db.Exec("DROP TRIGGER fail_retire"); err != nil {
		t.Fatal(err)
	}
	check("pending")
	if status := s.indexStatus(); status.Retryable || status.Committed != 5 {
		t.Fatalf("retry should restore all five committed rows: %+v", status)
	}
	if err := os.Rename(path+".archived", path); err != nil {
		t.Fatal(err)
	}
	check("success")
}
