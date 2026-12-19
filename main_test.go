package main

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestJournal(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "private #1.db")
	writer, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	_, err = writer.Exec(`CREATE TABLE events(seq INTEGER PRIMARY KEY,session_id TEXT DEFAULT 's1',
 worktree TEXT DEFAULT '/private/project',agent TEXT DEFAULT 'codex',subagent TEXT, tool TEXT,kind TEXT,ok INTEGER,
 exit_code INTEGER,turn INTEGER DEFAULT 1,sandbox_bytes INTEGER DEFAULT 1024,returned_bytes INTEGER DEFAULT 100,
 created_at INTEGER DEFAULT 123,body TEXT DEFAULT 'secret',key TEXT DEFAULT 'private',path TEXT DEFAULT '/private/file');
 INSERT INTO events(tool,kind,ok,exit_code) VALUES
 (NULL,'prompt',NULL,NULL),('usage','cost',1,NULL),('ctx_stats','cmd',1,NULL),('Bash','toolerr',0,1),('Read','cmd',NULL,NULL);`)
	if err != nil {
		t.Fatal(err)
	}
	db, err := openJournal(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("DELETE FROM events"); err == nil {
		t.Fatal("journal is writable")
	}
	const addr = "127.0.0.1:9527"
	h := handler(addr, db, nil)
	query := func(host string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://"+host+"/api/calls", nil))
		return w
	}
	if query("example.com").Code != http.StatusForbidden {
		t.Fatal("unexpected Host allowed")
	}
	w := query(addr)
	var got struct {
		Calls           []Call
		Demo, Truncated bool
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Demo || got.Truncated || len(got.Calls) != 2 || got.Calls[0].OK != nil || got.Calls[1].Tool != "Bash" || *got.Calls[1].Exit != 1 || got.Calls[1].Project != "project" {
		t.Fatalf("bad calls: %+v", got)
	}
	if strings.Contains(w.Body.String(), "private") || strings.Contains(w.Body.String(), "secret") {
		t.Fatal("raw journal data exposed")
	}
	_, err = writer.Exec(`WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n < ?) INSERT INTO events(tool,kind) SELECT 'Read','cmd' FROM seq`, limit)
	if err != nil {
		t.Fatal(err)
	}
	records, more, err := calls(t.Context(), db)
	if err != nil || !more || len(records) != limit || records[0].ID != limit+5 {
		t.Fatalf("refresh: %v, truncated: %v, count: %d", err, more, len(records))
	}
}

func TestMissingJournal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.db")
	db, err := openJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, _, err := calls(t.Context(), db); err == nil {
		t.Fatal("missing database should fail")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("created missing database")
	}
}
