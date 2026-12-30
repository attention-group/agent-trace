package main

import (
	"cmp"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

type sessionSummary struct {
	sessionKeys
	Session  string `json:"session"`
	Project  string `json:"project"`
	At       int64  `json:"at"`
	Calls    int    `json:"calls"`
	Failures int    `json:"failures"`
}

// Immutable after publication. Paging never walks the source files or reads call bodies.
type sessionListing struct {
	rows     []sessionSummary
	projects map[string]string
	version  string
	skipped  int
}

func listSessions(data map[sessionKeys]*sessionData, skipped int) sessionListing {
	list := sessionListing{projects: map[string]string{}, skipped: skipped}
	for keys, d := range data {
		row := sessionSummary{sessionKeys: keys, Calls: len(d.calls)}
		if len(d.calls) > 0 {
			c := d.calls[0]
			row.Session, row.Project, row.At = c.Session, c.Project, c.At
			for _, c := range d.calls {
				if c.OK != nil && *c.OK == 0 {
					row.Failures++
				}
			}
		} else {
			p := d.points[0]
			row.Session, row.Project, row.At = p.Session, p.Project, p.At
		}
		for _, p := range d.points {
			row.At = max(row.At, p.At)
		}
		row.At = max(row.At, d.lastActivity)
		list.projects[keys.ProjectID] = row.Project
		list.rows = append(list.rows, row)
	}
	slices.SortFunc(list.rows, func(a, b sessionSummary) int {
		if a.At != b.At {
			return cmp.Compare(b.At, a.At)
		}
		return cmp.Compare(b.SessionKey, a.SessionKey)
	})
	hash := sha256.New()
	_ = json.NewEncoder(hash).Encode(list.rows)
	list.version = fmt.Sprintf("%x", hash.Sum(nil))
	return list
}

func (s *sessionReader) serveSessions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(q["projectId"]) > 1 || len(q["cursor"]) > 1 || len(q["limit"]) > 1 {
		http.Error(w, "invalid query", 400)
		return
	}
	size := 25
	if q.Has("limit") {
		size, err = strconv.Atoi(q.Get("limit"))
		if err != nil || size < 1 || size > 100 {
			http.Error(w, "invalid limit", 400)
			return
		}
	}
	project, cursor := q.Get("projectId"), q.Get("cursor")
	select {
	case <-s.index.done:
	case <-r.Context().Done():
		return
	}
	if s.index.err != nil {
		http.Error(w, "索引初始化失败，请检查索引版本和目录权限。", 503)
		return
	}
	offset := 0
	var version, check string
	if cursor != "" {
		raw, rest, _ := strings.Cut(cursor, ".")
		version, check, _ = strings.Cut(rest, ".")
		offset, err = strconv.Atoi(raw)
		if err != nil || offset <= 0 || check != stableKey("sessions", project, raw, version) {
			http.Error(w, "invalid cursor", 400)
			return
		}
	}
	// A continuation can be the first request after a restart. Rebuild the
	// missing snapshot once, but never rescan just to load another page.
	s.mu.Lock()
	list := s.listing
	s.mu.Unlock()
	if cursor == "" || list.version == "" {
		if _, err := s.snapshot(r.Context()); err != nil {
			http.Error(w, "无法读取会话目录。", 503)
			return
		}
		s.mu.Lock()
		list = s.listing
		s.mu.Unlock()
	}
	if cursor != "" && version != list.version {
		http.Error(w, "session list changed", 409)
		return
	}
	items := make([]sessionSummary, 0, size)
	var next *string
	matched := 0
	for _, row := range list.rows {
		if project != "" && row.ProjectID != project {
			continue
		}
		if matched < offset {
			matched++
			continue
		}
		if len(items) == size {
			raw := strconv.Itoa(offset + size)
			token := raw + "." + list.version + "." + stableKey("sessions", project, raw, list.version)
			next = &token
			break
		}
		items = append(items, row)
	}
	if offset != 0 && len(items) == 0 {
		http.Error(w, "invalid cursor", 400)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	page := map[string]any{"items": items, "nextCursor": next, "skipped": list.skipped}
	if offset == 0 {
		page["projects"] = list.projects
	}
	json.NewEncoder(w).Encode(page)
}

// Preserve the existing timeline and patch review without downloading unrelated sessions.
func (s *sessionReader) serveSessionSnapshot(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(q["projectId"]) != 1 || q.Get("projectId") == "" {
		http.Error(w, "invalid project", 400)
		return
	}
	d, err := s.lookupSession(r.Context(), q.Get("projectId"), r.PathValue("id"))
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "session unavailable", 503)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if q.Get("view") == "timeline" {
		d.writeTimeline(w, callFilter{project: q.Get("projectId"), session: r.PathValue("id")})
		return
	}
	calls, points := d.copyRows()
	json.NewEncoder(w).Encode(sessionSnapshot{Source: "codex", Calls: calls, Context: points})
}
