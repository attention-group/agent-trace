package main

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"sync"
)

// Analysis gets the same deduplicated rows and recorded order as /api/calls,
// without a writer, file access, or an implicit refresh.
type sessionQuery func(ctx context.Context, projectID, sessionKey string) ([]Call, []sessionObservation, error)

var errIndexUnavailable = errors.New("session index unavailable")

type sessionData struct {
	lastActivity int64
	calls        []*Call
	points       []*sessionObservation

	versionOnce sync.Once
	version     string
}

// Publish only after a successful walk. The snapshot contains committed batches
// only, including when a later batch failed and must be retried.
func (s *sessionReader) publish(snap sessionSnapshot) {
	s.published = make(map[sessionKeys]*sessionData)
	group := func(keys sessionKeys) *sessionData {
		if s.published[keys] == nil {
			s.published[keys] = &sessionData{}
		}
		return s.published[keys]
	}
	for i := range snap.Calls {
		c := &snap.Calls[i]
		d := group(c.sessionKeys)
		d.calls = append(d.calls, c)
	}
	for i := range snap.Context {
		p := &snap.Context[i]
		d := group(p.sessionKeys)
		d.points = append(d.points, p)
	}
	for _, file := range s.files {
		if d := s.published[keysForSession("codex", file.root, file.session)]; d != nil {
			d.lastActivity = max(d.lastActivity, file.lastActivity)
		}
	}
	s.listing = listSessions(s.published, snap.Skipped)
}

// Published rows are immutable. A reader can retain its generation while a
// subsequent refresh replaces the map.
func (s *sessionReader) lookupSession(ctx context.Context, projectID, sessionKey string) (*sessionData, error) {
	if s == nil || s.index == nil {
		return nil, errIndexUnavailable
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.published == nil {
		return nil, errIndexUnavailable
	}
	d := s.published[sessionKeys{ProjectID: projectID, SessionKey: sessionKey}]
	if d == nil {
		// A cold reader cannot recover old metadata from a replaced file.
		// An incomplete scan cannot establish that a session is absent.
		if s.index.retryable {
			return nil, errIndexUnavailable
		}
		return nil, sql.ErrNoRows
	}
	return d, nil
}

func (s *sessionReader) readSession(ctx context.Context, projectID, sessionKey string) ([]Call, []sessionObservation, error) {
	d, err := s.lookupSession(ctx, projectID, sessionKey)
	if err != nil {
		return nil, nil, err
	}
	calls, points := d.copyRows()
	return calls, points, nil
}

func (d *sessionData) copyRows() ([]Call, []sessionObservation) {
	calls := make([]Call, len(d.calls))
	for i, row := range d.calls {
		c := *row
		c.Files = slices.Clone(c.Files)
		c.OK, c.Exit = copyValue(c.OK), copyValue(c.Exit)
		c.Output, c.Duration = copyValue(c.Output), copyValue(c.Duration)
		c.Subagent = copyValue(c.Subagent)
		calls[i] = c
	}
	points := make([]sessionObservation, len(d.points))
	for i, row := range d.points {
		p := *row
		p.Input, p.Output, p.Cached = copyValue(p.Input), copyValue(p.Output), copyValue(p.Cached)
		points[i] = p
	}
	return calls, points
}

func copyValue[T any](v *T) *T {
	if v == nil {
		return nil
	}
	c := *v
	return &c
}
