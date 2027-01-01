package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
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
	row.at = b.recordActivity(e.Timestamp)
	b.events = append(b.events, row)
	return true
}

// The session list uses event times, including completion of a long-running
// call. Restore the same ordering when replaying the committed prefix.
func (r *rollout) recordActivity(timestamp string) *int64 {
	at, err := time.Parse(time.RFC3339Nano, timestamp)
	if err != nil {
		return nil
	}
	ms := at.UnixMilli()
	r.lastActivity = max(r.lastActivity, ms)
	return &ms
}

// On restart replay the committed prefix into private parser state. Publish
// it only if the bytes still match the checkpoint, even for equal file sizes.
func (s *sessionReader) restorePrefix(ctx context.Context, r *rollout, source string, f io.ReaderAt) error {
	var generation, end int64
	var want []byte
	err := s.index.db.QueryRowContext(ctx, `SELECT generation,byte_offset,prefix_sha256
		FROM import_cursors LEFT JOIN source_fingerprints USING(source_id) WHERE source_id=?`, source).Scan(&generation, &end, &want)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	r.prefix = sha256.New()
	if err == sql.ErrNoRows {
		return nil
	}
	if len(want) == sha256.Size && end <= r.info.Size() {
		replay := rollout{source: source, info: r.info, records: make(map[string]*Call), project: "未指定项目", generation: generation, prefix: r.prefix}
		nextID := s.nextID
		reader := bufio.NewReaderSize(io.NewSectionReader(f, 0, end), 64<<10)
		err := scanLines(ctx, reader, replay.prefix, func(line []byte, size int64) error {
			var e event
			before := len(replay.history.points)
			if json.Unmarshal(line, &e) != nil || e.Type == "" || !replay.apply(e, line, &nextID) {
				replay.skipped++
			} else {
				replay.committed++
				replay.recordActivity(e.Timestamp)
			}
			if len(replay.history.points) > before {
				replay.lastPointOffset = replay.offset
			}
			replay.offset += size
			return nil
		})
		if err != nil {
			return err
		}
		if replay.offset == end && bytes.Equal(replay.prefix.Sum(nil), want) {
			if r.offset == 0 || r.offset != end || r.generation != generation {
				copy(replay.digest[:], want)
				replay.resumed = end > 0
				*r, s.nextID = replay, nextID
			}
			return nil
		}
	}
	*r = rollout{source: source, info: r.info, records: make(map[string]*Call), project: "未指定项目",
		generation: generation + 1, rebuild: true, prefix: sha256.New()}
	return nil
}

func (r *rollout) matchesPrefix(f io.ReaderAt) bool {
	h := sha256.New()
	n, err := io.Copy(h, io.NewSectionReader(f, 0, r.offset))
	return err == nil && n == r.offset && bytes.Equal(h.Sum(nil), r.digest[:])
}

func (s *sessionReader) ingest(ctx context.Context, r *rollout, source string, f io.ReaderAt) error {
	// A rewrite can grow the file too. Verify the committed bytes without
	// parsing them again before treating the new suffix as an append.
	// A previous scan may have advanced the shared running hash before a
	// later error prevented publishing that scan's new offset.
	if r.prefix != nil && (!bytes.Equal(r.prefix.Sum(nil), r.digest[:]) || !r.matchesPrefix(f)) {
		r.prefix = nil
	}
	if r.prefix == nil {
		if err := s.restorePrefix(ctx, r, source, f); err != nil {
			return err
		}
	}
	reader := bufio.NewReaderSize(io.NewSectionReader(f, r.offset, r.info.Size()-r.offset), 64<<10)
	var b *importBatch
	flush := func() error {
		if b == nil {
			return nil
		}
		if err := b.commit(ctx, s.index, source); err != nil {
			return err
		}
		b.rebuilt = b.rebuilt || b.rebuild
		b.rebuild = false
		maps.Copy(r.records, b.records)
		b.records = r.records
		if n := len(r.history.points); n > 0 {
			b.history.points = append(r.history.points[:n-1], b.history.points...)
		}
		*r, s.nextID = b.rollout, b.nextID
		b = nil
		return nil
	}
	err := scanLines(ctx, reader, r.prefix, func(line []byte, size int64) error {
		if b == nil {
			b = newBatch(r, s.nextID)
		}
		if !b.parse(r, line) {
			b.skipped++
		} else {
			b.committed++
		}
		b.offset += size
		// A long partial tail may enter the live hash before the final flush.
		r.prefix.Sum(b.digest[:0])
		b.lines++
		if b.lines == batchLines {
			return flush()
		}
		return nil
	})
	if err != nil {
		return err
	}
	if r.rebuild && b == nil {
		// Even an empty or unfinished replacement invalidates the old rows.
		r.prefix.Reset()
		b = newBatch(r, s.nextID)
		r.prefix.Sum(b.digest[:0])
	}
	if err := flush(); err != nil {
		return err
	}
	r.partial = r.offset < r.info.Size()
	if r.info.Size()-r.offset >= int64(reader.Size()) {
		// ReadSlice may already have hashed fragments of an unfinished line.
		r.prefix = nil
	}
	return nil
}

func (b *importBatch) commit(ctx context.Context, index *indexInit, source string) error {
	tx, err := index.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if b.rebuild {
		if err := invalidateSource(tx, source); err != nil {
			return err
		}
	}
	keys := keysForSession("codex", b.root, b.session)
	var session *string
	if b.session != "" {
		session = &keys.SessionKey
		if _, err := tx.Exec(`INSERT INTO projects(project_id,name) VALUES (?,?) ON CONFLICT DO NOTHING`, keys.ProjectID, b.project); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO sessions(session_key,project_id,agent,session_id,last_activity_ms)
			VALUES (?,?,'codex',?,?) ON CONFLICT(session_key) DO UPDATE SET
			last_activity_ms=max(last_activity_ms,excluded.last_activity_ms)`, keys.SessionKey, keys.ProjectID, b.session, b.lastActivity); err != nil {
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
		if err := writeCall(tx, source, keys.SessionKey, id, c); err != nil {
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
	result, err := tx.Exec(`INSERT INTO import_cursors(source_id,generation,byte_offset) VALUES (?,?,?)
		ON CONFLICT(source_id) DO UPDATE SET generation=excluded.generation, byte_offset=excluded.byte_offset
		WHERE (excluded.generation,excluded.byte_offset) > (generation,byte_offset)`, source, b.generation, b.offset)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return errors.New("index cursor was not advanced")
	}
	if _, err := tx.Exec(`INSERT INTO source_fingerprints(source_id,prefix_sha256) VALUES (?,?)
		ON CONFLICT(source_id) DO UPDATE SET prefix_sha256=excluded.prefix_sha256`, source, b.digest[:]); err != nil {
		return err
	}
	return index.live.commit(tx)
}

// Keep the generation counter but invalidate the checkpoint. A file returning
// at the same path must be imported again with a fresh generation.
func (index *indexInit) retireSources(ctx context.Context, sources []string) error {
	tx, err := index.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, source := range sources {
		if err := invalidateSource(tx, source); err != nil {
			return err
		}
		if _, err := tx.Exec("DELETE FROM source_fingerprints WHERE source_id=?", source); err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE import_cursors SET byte_offset=0 WHERE source_id=?", source); err != nil {
			return err
		}
	}
	return index.live.commit(tx)
}

// Discard derived rows only for this source. Shared sessions still belong
// to their other copies, and unrelated projects must remain untouched.
func invalidateSource(tx *sql.Tx, source string) error {
	if _, err := tx.Exec(`INSERT INTO notifications(kind,at_ms) VALUES ('reset',?)`, time.Now().UnixMilli()); err != nil {
		return err
	}
	rows, err := tx.Query(`SELECT DISTINCT session_key FROM events
		WHERE source_id=? AND session_key IS NOT NULL`, source)
	if err != nil {
		return err
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return err
		}
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM token_usage WHERE event_seq IN (SELECT seq FROM events WHERE source_id=?)`, source); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM events WHERE source_id=?", source); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM source_calls WHERE source_id=?", source); err != nil {
		return err
	}
	for _, key := range keys {
		if _, err := tx.Exec("DELETE FROM tool_calls WHERE session_key=?", key); err != nil {
			return err
		}
		// Re-elect the best remaining copy for each call in a shared session.
		if _, err := tx.Exec(selectCalls+" WHERE session_key=?"+preferCompleted, key); err != nil {
			return err
		}
		var project string
		err := tx.QueryRow(`SELECT project_id FROM sessions WHERE session_key=?
			AND NOT EXISTS(SELECT 1 FROM events WHERE session_key=?)`, key, key).Scan(&project)
		if err == sql.ErrNoRows {
			if _, err := tx.Exec("UPDATE sessions SET last_activity_ms=COALESCE((SELECT MAX(at_ms) FROM events WHERE session_key=?),0) WHERE session_key=?", key, key); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec("DELETE FROM sessions WHERE session_key=?", key); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM projects WHERE project_id=?
			AND NOT EXISTS(SELECT 1 FROM sessions WHERE project_id=?)`, project, project); err != nil {
			return err
		}
	}
	return nil
}

const selectCalls = `INSERT INTO tool_calls(call_key,session_key,call_id,tool,started_ms,ended_ms,status,duration_ms,output_bytes)
	SELECT call_key,session_key,call_id,tool,started_ms,ended_ms,status,duration_ms,output_bytes FROM source_calls`

// Visit completed copies first, then ignore duplicates.
const preferCompleted = ` ORDER BY status='pending',source_id ON CONFLICT(call_key) DO NOTHING`

func writeCall(tx *sql.Tx, source, session, id string, c *Call) error {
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
	if _, err := tx.Exec(`INSERT INTO source_calls(call_key,source_id,session_key,call_id,tool,started_ms,ended_ms,status,duration_ms,output_bytes)
		VALUES (?,?,?,?,?,?,?,?,?,?) ON CONFLICT(call_key,source_id) DO UPDATE SET
		tool=excluded.tool,started_ms=excluded.started_ms,ended_ms=excluded.ended_ms,
		status=excluded.status,duration_ms=excluded.duration_ms,output_bytes=excluded.output_bytes`,
		key, source, session, id, c.Tool, c.At, end, status, c.Duration, c.Output); err != nil {
		return err
	}
	// A copied rollout or repeated event need not change the winning call.
	result, err := tx.Exec(selectCalls+` WHERE call_key=? ORDER BY status='pending',source_id LIMIT 1
        ON CONFLICT(call_key) DO UPDATE SET tool=excluded.tool,started_ms=excluded.started_ms,
        ended_ms=excluded.ended_ms,status=excluded.status,duration_ms=excluded.duration_ms,output_bytes=excluded.output_bytes
        WHERE (tool,started_ms,ended_ms,status,duration_ms,output_bytes) IS NOT
              (excluded.tool,excluded.started_ms,excluded.ended_ms,excluded.status,excluded.duration_ms,excluded.output_bytes)`, key)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		return err
	}
	_, err = tx.Exec(`INSERT INTO notifications(kind,session_key,call_key,at_ms) VALUES ('call',?,?,?)`,
		session, key, time.Now().UnixMilli())
	return err
}
