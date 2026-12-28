package main

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"time"
)

const batchLines = 100

type indexedEvent struct {
	offset int64
	kind   string
	at     *int64
}

// The parser can finish a previous call or enrich the previous usage point.
// Keep those changes private until SQLite has committed the whole batch.
type importBatch struct {
	rollout
	nextID       int64
	events       []indexedEvent
	pointOffsets []int64
	lines        int
}

func newBatch(r *rollout, nextID int64) *importBatch {
	b := &importBatch{rollout: *r, nextID: nextID}
	b.records = make(map[string]*Call)
	b.history.responses = maps.Clone(r.history.responses)
	if n := len(r.history.points); n > 0 {
		b.history.points = []observation{r.history.points[n-1]}
		b.pointOffsets = []int64{r.lastPointOffset}
	}
	return b
}

func (b *importBatch) parse(r *rollout, line []byte) bool {
	var e event
	if json.Unmarshal(line, &e) != nil || e.Type == "" {
		return false
	}
	for _, id := range []string{e.Payload.Call, e.Payload.Item.ID} {
		if c := r.records[id]; c != nil && b.records[id] == nil {
			copy := *c
			b.records[id] = &copy
		}
	}
	if !b.apply(e, line, &b.nextID) {
		return false
	}
	if len(b.history.points) > len(b.pointOffsets) {
		b.lastPointOffset = b.offset
		b.pointOffsets = append(b.pointOffsets, b.offset)
	}
	row := indexedEvent{offset: b.offset, kind: e.Type}
	if at, err := time.Parse(time.RFC3339Nano, e.Timestamp); err == nil {
		ms := at.UnixMilli()
		row.at = &ms
	}
	b.events = append(b.events, row)
	return true
}

func (s *sessionReader) ingest(ctx context.Context, r *rollout, source string, reader *bufio.Reader) error {
	db := s.index.db
	if r.offset == 0 && r.generation == 0 {
		var end int64
		err := db.QueryRowContext(ctx, "SELECT generation, byte_offset FROM import_cursors WHERE source_id=?", source).Scan(&r.generation, &end)
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		if end > r.info.Size() {
			r.generation++
		}
	}
	var b *importBatch
	flush := func() error {
		if b == nil {
			return nil
		}
		if err := b.commit(ctx, db, source); err != nil {
			return err
		}
		if len(b.superseded) > 0 {
			session := keysForSession("codex", b.root, b.session).SessionKey
			for id := range b.records {
				delete(b.superseded, stableKey("call", session, id))
			}
		}
		maps.Copy(r.records, b.records)
		b.records = r.records
		if n := len(r.history.points); n > 0 {
			b.history.points = append(r.history.points[:n-1], b.history.points...)
		}
		*r, s.nextID = b.rollout, b.nextID
		b = nil
		return nil
	}
	err := scanLines(ctx, reader, func(line []byte, size int64) error {
		if b == nil {
			b = newBatch(r, s.nextID)
		}
		if !b.parse(r, line) {
			b.skipped++
		} else {
			b.committed++
		}
		b.offset += size
		b.lines++
		if b.lines == batchLines {
			return flush()
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := flush(); err != nil {
		return err
	}
	r.partial = r.offset < r.info.Size()
	return nil
}

func (b *importBatch) commit(ctx context.Context, db *sql.DB, source string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	keys := keysForSession("codex", b.root, b.session)
	var session *string
	if b.session != "" {
		session = &keys.SessionKey
		var latest int64
		for _, row := range b.events {
			if row.at != nil {
				latest = max(latest, *row.at)
			}
		}
		if _, err := tx.Exec(`INSERT INTO projects(project_id,name) VALUES (?,?) ON CONFLICT DO NOTHING`, keys.ProjectID, b.project); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO sessions(session_key,project_id,agent,session_id,last_activity_ms)
			VALUES (?,?,'codex',?,?) ON CONFLICT(session_key) DO UPDATE SET
			last_activity_ms=max(last_activity_ms,excluded.last_activity_ms)`, keys.SessionKey, keys.ProjectID, b.session, latest); err != nil {
			return err
		}
	}
	for _, row := range b.events {
		if _, err := tx.Exec(`INSERT INTO events(session_key,source_id,generation,byte_offset,kind,at_ms)
			VALUES (?,?,?,?,?,?) ON CONFLICT(source_id,generation,byte_offset) DO NOTHING`,
			session, source, b.generation, row.offset, row.kind, row.at); err != nil {
			return err
		}
	}
	for id, c := range b.records {
		if err := b.writeCall(tx, keys.SessionKey, id, c); err != nil {
			return err
		}
	}
	for i, p := range b.history.points {
		// A mirror report may have enriched the last point of the previous batch.
		if _, err := tx.Exec(`INSERT INTO token_usage(event_seq,source,input_tokens,cached_tokens,output_tokens,window_tokens,compacted)
			VALUES ((SELECT seq FROM events WHERE source_id=? AND generation=? AND byte_offset=?),?,?,?,?,NULLIF(?,0),?)
			ON CONFLICT(event_seq) DO UPDATE SET source=excluded.source,cached_tokens=excluded.cached_tokens,
			output_tokens=excluded.output_tokens,window_tokens=excluded.window_tokens`,
			source, b.generation, b.pointOffsets[i], p.Source, p.Input, p.Cached, p.Output, p.Window, p.Compacted); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`INSERT INTO import_cursors(source_id,generation,byte_offset) VALUES (?,?,?)
		ON CONFLICT(source_id) DO UPDATE SET generation=excluded.generation, byte_offset=excluded.byte_offset
		WHERE (excluded.generation,excluded.byte_offset) > (generation,byte_offset)`, source, b.generation, b.offset); err != nil {
		return err
	}
	return tx.Commit()
}

func (b *importBatch) writeCall(tx *sql.Tx, session, id string, c *Call) error {
	status := "unknown"
	switch {
	case c.Pending:
		status = "pending"
	case c.OK != nil && *c.OK == 1:
		status = "success"
	case c.OK != nil && *c.OK == 0:
		status = "failure"
	}
	var end *int64
	if c.Duration != nil && !c.Pending {
		ms := c.At + *c.Duration
		end = &ms
	}
	key := stableKey("call", session, id)
	_, err := tx.Exec(`INSERT INTO tool_calls(call_key,session_key,call_id,tool,started_ms,ended_ms,status,duration_ms,output_bytes)
		VALUES (?,?,?,?,?,?,?,?,?) ON CONFLICT(call_key) DO UPDATE SET
		tool=excluded.tool,started_ms=excluded.started_ms,ended_ms=excluded.ended_ms,
		status=excluded.status,duration_ms=excluded.duration_ms,output_bytes=excluded.output_bytes
		WHERE tool_calls.status='pending' OR excluded.status<>'pending' OR ?`,
		key, session, id, c.Tool, c.At, end, status, c.Duration, c.Output, b.superseded[key])
	return err
}
