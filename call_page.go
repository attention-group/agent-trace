package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

type callFilter struct {
	project, session, tool, status, key string
}

func callState(c *Call) string {
	switch {
	case c.Pending:
		return "pending"
	case c.OK != nil && *c.OK == 1:
		return "success"
	case c.OK != nil && *c.OK == 0:
		return "failed"
	default:
		return "unknown"
	}
}

func (f callFilter) matches(c *Call) bool {
	return (f.tool == "" || f.tool == c.Tool) &&
		(f.status == "" || f.status == callState(c)) &&
		(f.key == "" || f.key == c.CallKey)
}

func (f callFilter) checksum(offset, version string) string {
	return stableKey("calls", f.project, f.session, f.tool, f.status, f.key, offset, version)
}

// Bind the cursor to the published rows, including completions that change
// status without changing the number or order of calls.
func (d *sessionData) callVersion() string {
	d.versionOnce.Do(func() {
		hash := sha256.New()
		enc := json.NewEncoder(hash)
		for _, c := range d.calls {
			_ = enc.Encode(c)
		}
		d.version = fmt.Sprintf("%x", hash.Sum(nil))
	})
	return d.version
}

type callPage struct {
	Items      []*Call `json:"items"`
	NextCursor *string `json:"nextCursor"`
}

func (d *sessionData) pageCalls(f callFilter, offset, size int) callPage {
	page := callPage{Items: make([]*Call, 0, size)}
	for i := offset; i < len(d.calls); i++ {
		c := d.calls[i]
		if !f.matches(c) {
			continue
		}
		if len(page.Items) == size {
			raw, version := strconv.Itoa(i), d.callVersion()
			token := raw + "." + version + "." + f.checksum(raw, version)
			page.NextCursor = &token
			break
		}
		page.Items = append(page.Items, c)
	}
	return page
}

func (s *sessionReader) serveSessionCalls(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || q.Get("projectId") == "" {
		http.Error(w, "invalid query", 400)
		return
	}
	for _, v := range q {
		if len(v) != 1 || v[0] == "" {
			http.Error(w, "invalid parameter", 400)
			return
		}
	}
	f := callFilter{q.Get("projectId"), r.PathValue("id"), q.Get("tool"), q.Get("status"), q.Get("callKey")}
	switch f.status {
	case "", "failed", "success", "unknown", "pending":
	default:
		http.Error(w, "invalid status", 400)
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
	offset := 0
	var version string
	if cursor := q.Get("cursor"); cursor != "" {
		raw, rest, _ := strings.Cut(cursor, ".")
		var check string
		version, check, _ = strings.Cut(rest, ".")
		offset, err = strconv.Atoi(raw)
		if err != nil || offset <= 0 || check != f.checksum(raw, version) {
			http.Error(w, "invalid cursor", 400)
			return
		}
	}
	d, err := s.lookupSession(r.Context(), f.project, f.session)
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "session unavailable", 503)
		return
	}
	if offset > 0 {
		if version != d.callVersion() {
			http.Error(w, "calls changed", 409)
			return
		}
		if offset >= len(d.calls) || !f.matches(d.calls[offset]) {
			http.Error(w, "invalid cursor", 400)
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(d.pageCalls(f, offset, size))
}

// The first page and the review metadata must come from the same publication.
func (d *sessionData) writeTimeline(w http.ResponseWriter, f callFilter) {
	page := d.pageCalls(f, 0, 25)
	seen := map[string]bool{}
	tools := []string{}
	edits := []*Call{}
	for _, c := range d.calls {
		if !seen[c.Tool] {
			tools = append(tools, c.Tool)
			seen[c.Tool] = true
		}
		if len(c.Files) > 0 {
			edits = append(edits, c)
		}
	}
	result := map[string]any{"source": "codex", "calls": page.Items, "nextCursor": page.NextCursor,
		"context": d.points, "tools": tools, "edits": edits}
	if len(d.calls) > 0 {
		result["startedAt"] = d.calls[len(d.calls)-1].At
	}
	json.NewEncoder(w).Encode(result)
}
