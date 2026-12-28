package main

import (
	"bytes"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func initIndex(path string) error {
	db, err := openIndex(path)
	if err != nil {
		return err
	}
	return db.Close()
}

func TestIndexReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "trace #1.db")
	if err := initIndex(path); err != nil {
		t.Fatal(err)
	}
	db, err := openJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, table := range []string{"projects", "sessions", "events", "tool_calls", "token_usage", "import_cursors"} {
		var count int
		if err := db.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
			t.Fatalf("%s: count=%d, err=%v", table, count, err)
		}
	}
	writer, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if _, err := writer.Exec("INSERT INTO projects(project_id, name) VALUES ('p', 'shop')"); err != nil {
		t.Fatal(err)
	}
	if err := initIndex(path); err != nil {
		t.Fatal(err)
	}
	var name string
	if err := db.QueryRow("SELECT name FROM projects WHERE project_id='p'").Scan(&name); err != nil || name != "shop" {
		t.Fatalf("project lost on reopen: %q, %v", name, err)
	}
}

func TestIndexRejectsOtherDatabases(t *testing.T) {
	for _, setup := range []string{
		indexSchema + "PRAGMA user_version = 99",
		"PRAGMA application_id = 0x41545243; PRAGMA user_version = 1",
		"CREATE TABLE events (seq INTEGER)",
		`PRAGMA application_id = 0x41545243; PRAGMA user_version = 1;
		CREATE TABLE projects (wrong TEXT);
		CREATE TABLE sessions (wrong TEXT);
		CREATE TABLE events (wrong TEXT);
		CREATE TABLE tool_calls (wrong TEXT);
		CREATE TABLE token_usage (wrong TEXT);
		CREATE TABLE import_cursors (wrong TEXT);`,
		strings.Replace(indexSchema, " CHECK (byte_offset >= 0)", "", 1),
	} {
		path := filepath.Join(t.TempDir(), "existing.db")
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(setup); err != nil {
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := initIndex(path); err == nil {
			t.Fatalf("accepted %s", setup)
		}
		after, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatalf("modified existing database: %s, %v", setup, err)
		}
	}
}
