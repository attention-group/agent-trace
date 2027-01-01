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
	live      liveState
}

func startIndex(path string) *indexInit {
	i := &indexInit{done: make(chan struct{})}
	go func() {
		i.db, i.err = openIndex(path)
		if i.err == nil {
			i.err = i.db.QueryRow(`SELECT coalesce(max(seq),0), coalesce((SELECT committed_at FROM live_checkpoint),0) FROM notifications`).Scan(&i.live.Seq, &i.live.CommittedAt)
			if i.err != nil {
				i.db.Close()
				i.db = nil
			}
		}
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
	Resumed   int  `json:"resumed"`
	Rebuilt   int  `json:"rebuilt"`
}

func (s *sessionReader) indexStatus() indexStatus {
	if s == nil || s.index == nil {
		return indexStatus{}
	}
	select {
	case <-s.index.done:
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.progress()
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
	if app == 0x41545243 && version >= 1 && version <= 3 {
		// Only accept the definitions written by this version, including constraints.
		tables := indexTables
		if version >= 2 {
			tables = append(tables, fingerprintTable, sourceCallsTable)
		}
		if version == 3 {
			tables = append(tables, notificationTable, checkpointTable)
		}
		for _, ddl := range tables {
			var found bool
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type = 'table' AND sql = ?)`, ddl).Scan(&found); err != nil {
				return err
			}
			if !found {
				return errors.New("incomplete or incompatible index")
			}
		}
		if version == 3 {
			return tx.Commit()
		}
	} else if app != 0 || version != 0 || objects != 0 {
		return errors.New("unrecognized database or unsupported index version")
	} else if _, err := tx.Exec(indexSchema); err != nil {
		return err
	}
	// A v1 cursor has no evidence about the bytes at that path. Rebuild it
	// on first use rather than trusting a digest taken after a replacement.
	if version < 2 {
		if _, err := tx.Exec(fingerprintTable + "; " + sourceCallsTable); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(notificationTable + "; " + checkpointTable + "; PRAGMA user_version = 3;"); err != nil {
		return err
	}
	return tx.Commit()
}

const fingerprintTable = `CREATE TABLE source_fingerprints (
  source_id TEXT PRIMARY KEY REFERENCES import_cursors,
  prefix_sha256 BLOB NOT NULL CHECK (length(prefix_sha256) = 32)
) STRICT`

// Keep each copy's derived fields so replacing a file can restore a
// different copy's pending or completed result, including after restart.
const sourceCallsTable = `CREATE TABLE source_calls (
  call_key TEXT NOT NULL,
  source_id TEXT NOT NULL,
  session_key TEXT NOT NULL REFERENCES sessions,
  call_id TEXT NOT NULL,
  tool TEXT NOT NULL,
  started_ms INTEGER NOT NULL,
  ended_ms INTEGER,
  status TEXT NOT NULL,
  duration_ms INTEGER,
  output_bytes INTEGER,
  PRIMARY KEY (call_key, source_id)
) STRICT`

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

// Caller holds s.mu after initialization.
func (s *sessionReader) progress() indexStatus {
	status := indexStatus{Enabled: true, Ready: s.index.err == nil, Failed: s.index.err != nil, Retryable: s.index.retryable}
	if status.Ready {
		for _, file := range s.files {
			if file.resumed {
				status.Resumed++
			}
			if file.rebuilt {
				status.Rebuilt++
			}
			status.Committed += file.committed
			status.Skipped += file.skipped
			if file.partial {
				status.Partial++
			}
		}
	}
	return status
}
