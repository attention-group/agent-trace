package main

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
)

type indexInit struct {
	done      chan struct{}
	db        *sql.DB
	err       error
	retryable bool
}

func startIndex(path string) *indexInit {
	i := &indexInit{done: make(chan struct{})}
	go func() {
		i.db, i.err = openIndex(path)
		close(i.done)
	}()
	return i
}

type indexStatus struct {
	Enabled   bool `json:"enabled"`
	Ready     bool `json:"ready"`
	Failed    bool `json:"failed"`
	Committed int  `json:"committed"`
	Skipped   int  `json:"skipped"`
	Partial   int  `json:"partial"`
	Retryable bool `json:"retryable"`
}

func (s *sessionReader) indexStatus() indexStatus {
	if s == nil || s.index == nil {
		return indexStatus{}
	}
	select {
	case <-s.index.done:
		s.mu.Lock()
		defer s.mu.Unlock()
		status := indexStatus{Enabled: true, Ready: s.index.err == nil, Failed: s.index.err != nil, Retryable: s.index.retryable}
		if status.Ready {
			for _, file := range s.files {
				status.Committed += file.committed
				status.Skipped += file.skipped
				if file.partial {
					status.Partial++
				}
			}
		}
		return status
	default:
		return indexStatus{Enabled: true}
	}
}

func openIndex(path string) (*sql.DB, error) {
	if strings.EqualFold(filepath.Ext(path), ".jsonl") {
		return nil, errors.New("index cannot be a rollout")
	}
	db, err := openSQLite(path, "mode=rwc&_pragma=foreign_keys(1)&_pragma=busy_timeout(1000)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := initializeSchema(db); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func initializeSchema(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Only initialize an empty database. Never adopt a Context Mode journal.
	var app, version, objects int
	if err := tx.QueryRow(`SELECT application_id, user_version, (SELECT count(*) FROM sqlite_schema)
		FROM pragma_application_id, pragma_user_version`).Scan(&app, &version, &objects); err != nil {
		return err
	}
	if app == 0x41545243 && version == 1 {
		// Only accept the definitions written by this version, including constraints.
		for _, ddl := range indexTables {
			var found bool
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type = 'table' AND sql = ?)`, ddl).Scan(&found); err != nil {
				return err
			}
			if !found {
				return errors.New("incomplete or incompatible index")
			}
		}
		return tx.Commit()
	}
	if app != 0 || version != 0 || objects != 0 {
		return errors.New("unrecognized database or unsupported index version")
	}
	if _, err := tx.Exec(indexSchema); err != nil {
		return err
	}
	return tx.Commit()
}

var indexTables = []string{
	`CREATE TABLE projects (
  project_id TEXT PRIMARY KEY,
  name TEXT NOT NULL
) STRICT`,
	`CREATE TABLE sessions (
  session_key TEXT PRIMARY KEY,
  project_id TEXT NOT NULL REFERENCES projects,
  agent TEXT NOT NULL,
  session_id TEXT NOT NULL,
  last_activity_ms INTEGER NOT NULL,
  UNIQUE (project_id, agent, session_id)
) STRICT`,
	`CREATE TABLE events (
  seq INTEGER PRIMARY KEY,
  session_key TEXT REFERENCES sessions,
  source_id TEXT NOT NULL,
  generation INTEGER NOT NULL CHECK (generation >= 0),
  byte_offset INTEGER NOT NULL CHECK (byte_offset >= 0),
  kind TEXT NOT NULL,
  at_ms INTEGER,
  UNIQUE (source_id, generation, byte_offset)
) STRICT`,
	`CREATE TABLE tool_calls (
  call_key TEXT PRIMARY KEY,
  session_key TEXT NOT NULL REFERENCES sessions,
  call_id TEXT NOT NULL CHECK (call_id <> ''),
  tool TEXT NOT NULL,
  started_ms INTEGER NOT NULL,
  ended_ms INTEGER,
  status TEXT NOT NULL CHECK (status IN ('pending', 'success', 'failure', 'unknown')),
  duration_ms INTEGER CHECK (duration_ms >= 0),
  output_bytes INTEGER CHECK (output_bytes >= 0),
  UNIQUE (session_key, call_id)
) STRICT`,
	`CREATE TABLE token_usage (
  event_seq INTEGER PRIMARY KEY REFERENCES events,
  source TEXT NOT NULL,
  input_tokens INTEGER CHECK (input_tokens >= 0),
  cached_tokens INTEGER,
  output_tokens INTEGER,
  window_tokens INTEGER,
  compacted INTEGER NOT NULL CHECK (compacted IN (0, 1))
) STRICT`,
	`CREATE TABLE import_cursors (
  source_id TEXT PRIMARY KEY,
  generation INTEGER NOT NULL CHECK (generation >= 0),
  byte_offset INTEGER NOT NULL CHECK (byte_offset >= 0)
) STRICT`,
}

var indexSchema = strings.Join(indexTables, ";\n") + `;
PRAGMA application_id = 0x41545243;
PRAGMA user_version = 1;
`
