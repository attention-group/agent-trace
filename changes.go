package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Only derived metadata leaves the reader on the normal snapshot path.
type fileEdit struct {
	Path    string `json:"path"`
	MoveTo  string `json:"moveTo,omitempty"`
	Action  string `json:"action"`
	Added   int    `json:"added"`
	Removed int    `json:"removed"`
	HasDiff bool   `json:"hasDiff"`
}

type patchLocation struct {
	offset int64
	size   int
	hash   [32]byte
}

type patch struct {
	name, op, to, diff string
}

func displayPath(name, cwd string) string {
	clean := func(s string) string { return path.Clean(strings.ReplaceAll(s, "\\", "/")) }
	name = clean(name)
	if cwd != "" {
		name = strings.TrimPrefix(name, strings.TrimSuffix(clean(cwd), "/")+"/")
	}
	if strings.HasPrefix(name, "/") || strings.HasPrefix(name, "../") || strings.Contains(name, ":/") {
		return path.Base(name)
	}
	return name
}

func (p patch) summary(cwd string) fileEdit {
	f := fileEdit{Path: displayPath(p.name, cwd), Action: p.op, HasDiff: p.diff != ""}
	if p.to != "" {
		f.MoveTo = displayPath(p.to, cwd)
		f.Action = "move"
	}
	inHunk := false
	for line := range strings.SplitSeq(p.diff, "\n") {
		if strings.HasPrefix(line, "@@") {
			inHunk = true
		}
		if !inHunk && (strings.HasPrefix(line, "+++ ") || strings.HasPrefix(line, "--- ")) {
			continue
		}
		if strings.HasPrefix(line, "+") {
			f.Added++
		}
		if strings.HasPrefix(line, "-") {
			f.Removed++
		}
	}
	return f
}

// Applied events can be keyed by file (patch_apply_end) or an array (FileChange).
type changeRecord struct {
	Path    string          `json:"path"`
	Type    string          `json:"type"`
	Kind    json.RawMessage `json:"kind"`
	Move    string          `json:"move_path"`
	Diff    string          `json:"diff"`
	Unified string          `json:"unified_diff"`
	Content string          `json:"content"`
}

func changePatches(raw json.RawMessage) []patch {
	var rows []changeRecord
	if len(raw) == 0 {
		return nil
	}
	if raw[0] == '[' {
		if json.Unmarshal(raw, &rows) != nil {
			return nil
		}
	} else {
		var entries map[string]changeRecord
		if json.Unmarshal(raw, &entries) != nil {
			return nil
		}
		for name, row := range entries {
			row.Path = name
			rows = append(rows, row)
		}
		sort.Slice(rows, func(i, j int) bool { return rows[i].Path < rows[j].Path })
	}
	var patches []patch
	for _, row := range rows {
		if row.Path == "" {
			continue
		}
		if len(row.Kind) > 0 {
			var kind changeRecord
			if json.Unmarshal(row.Kind, &kind) == nil {
				row.Type = kind.Type
				if kind.Move != "" {
					row.Move = kind.Move
				}
			} else {
				json.Unmarshal(row.Kind, &row.Type)
			}
		}
		op := strings.ToLower(row.Type)
		switch op {
		case "add", "delete", "move":
		default:
			op = "update"
		}
		diff := row.Diff
		if diff == "" {
			diff = row.Unified
		}
		if diff == "" && row.Content != "" && (op == "add" || op == "delete") {
			prefix := "+"
			if op == "delete" {
				prefix = "-"
			}
			diff = prefix + strings.ReplaceAll(strings.TrimSuffix(row.Content, "\n"), "\n", "\n"+prefix)
		}
		patches = append(patches, patch{name: row.Path, to: row.Move, op: op, diff: diff})
	}
	return patches
}

func requestedPatches(raw json.RawMessage) []patch {
	var text string
	if json.Unmarshal(raw, &text) != nil {
		text = string(raw)
	}
	if strings.HasPrefix(strings.TrimSpace(text), "{") {
		var args struct{ Patch, Input string }
		if json.Unmarshal([]byte(text), &args) != nil {
			return nil
		}
		text = args.Patch
		if text == "" {
			text = args.Input
		}
	}
	var patches []patch
	var lines []string
	flush := func() {
		if len(patches) > 0 {
			patches[len(patches)-1].diff = strings.Join(lines, "\n")
		}
		lines = nil
	}
	for line := range strings.SplitSeq(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if line == "*** End Patch" {
			break
		}
		label, name, _ := strings.Cut(line, ": ")
		switch label {
		case "*** Add File", "*** Delete File", "*** Update File":
			flush()
			if name == "" {
				return nil
			}
			patches = append(patches, patch{name: name, op: strings.ToLower(strings.Fields(label)[1])})
		case "*** Move to":
			if len(patches) > 0 {
				patches[len(patches)-1].to = name
			}
		default:
			if len(patches) > 0 && (strings.HasPrefix(line, "@@") || strings.HasPrefix(line, "+") || strings.HasPrefix(line, "-") || strings.HasPrefix(line, " ")) {
				lines = append(lines, line)
			}
		}
	}
	flush()
	return patches
}

func (e event) patches() []patch {
	p := e.Payload
	switch e.Type {
	case "response_item":
		if len(p.Input) > 0 {
			return requestedPatches(p.Input)
		}
		return requestedPatches(p.Arguments)
	case "event_msg":
		if p.Type == "item_completed" {
			return changePatches(p.Item.Changes)
		}
		return changePatches(p.Changes)
	}
	return nil
}

func (r *rollout) recordPatch(c *Call, e event, line []byte) {
	patches := e.patches()
	if len(patches) == 0 {
		return
	}
	edits := make([]fileEdit, len(patches))
	for i, p := range patches {
		edits[i] = p.summary(r.cwd)
	}
	c.Files = edits
	c.location = patchLocation{r.offset, len(line), sha256.Sum256(line)}
	// Sequential IDs can be reused after a restart. Reserve the upper half
	// of JS safe integers for source- and revision-specific patch locations.
	if r.source != "" {
		key := stableKey("patch", r.source, strconv.FormatInt(r.generation, 10),
			strconv.FormatInt(r.offset, 10), hex.EncodeToString(c.location.hash[:]))
		id, _ := strconv.ParseInt(key[:13], 16, 64)
		c.ID = 1<<52 | id
	}
}

// A browser may request one already indexed patch. Never accept filesystem
// paths from a request, or read any of the files named in the patch.
func (s *sessionReader) readDiff(id int64, index int) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for filename, r := range s.files {
		for _, c := range r.records {
			if c.ID != id || index < 0 || index >= len(c.Files) || !c.Files[index].HasDiff {
				continue
			}
			info, err := os.Lstat(filename)
			if err != nil || !info.Mode().IsRegular() || !os.SameFile(info, r.info) {
				return "", false
			}
			f, err := os.Open(filename)
			if err != nil {
				return "", false
			}
			defer f.Close()
			// Verify the opened handle too: the path may change after Lstat.
			opened, err := f.Stat()
			if err != nil || !os.SameFile(info, opened) {
				return "", false
			}
			if r.source != "" && (r.stale || !r.matchesPrefix(f)) {
				return "", false
			}
			loc := c.location
			line := make([]byte, loc.size)
			if _, err = f.ReadAt(line, loc.offset); err != nil || sha256.Sum256(line) != loc.hash {
				return "", false
			}
			var e event
			if json.Unmarshal(line, &e) != nil {
				return "", false
			}
			patches := e.patches()
			if index >= len(patches) {
				return "", false
			}
			return patches[index].diff, true
		}
	}
	return "", false
}

func (s *sessionReader) serveDiff(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Header.Get("X-Agent-Trace") != "view-diff" {
		http.Error(w, "explicit request required", 403)
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	index, indexErr := strconv.Atoi(r.PathValue("index"))
	if err != nil || indexErr != nil {
		http.NotFound(w, r)
		return
	}
	diff, ok := s.readDiff(id, index)
	if !ok {
		http.Error(w, "来源已变化或差异不可用，请刷新后重试。", 409)
		return
	}
	const maxLines = 400
	const maxBytes = 64 << 10
	lines := strings.SplitN(diff, "\n", maxLines+1)
	truncated := len(lines) > maxLines || len(diff) > maxBytes
	if len(lines) > maxLines {
		diff = strings.Join(lines[:maxLines], "\n")
	}
	w.Header().Set("Content-Type", "application/json")
	if len(diff) > maxBytes {
		end := maxBytes
		for end > 0 && !utf8.RuneStart(diff[end]) {
			end--
		}
		diff = diff[:end]
	}
	json.NewEncoder(w).Encode(map[string]any{"diff": diff, "truncated": truncated})
}
