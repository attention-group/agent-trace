package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Keep only derived metadata and the last complete line offset in memory.
// Requests share a cursor, but their responses never reference mutable calls.
type sessionReader struct {
	dir       string
	index     *indexInit
	mu        sync.Mutex
	files     map[string]*rollout
	nextID    int64
	published map[sessionKeys]*sessionData
	listing   sessionListing
}

type rollout struct {
	source                   string
	prefix                   hash.Hash
	digest                   [sha256.Size]byte // Only the committed prefix, never a fragment of the pending tail.
	lastActivity             int64
	rebuild                  bool
	stale                    bool
	resumed, rebuilt         bool
	pendingNotice            bool
	generation               int64
	committed                int
	partial                  bool
	lastPointOffset          int64
	cwd                      string
	root                     string
	unpairedCount            int
	lastUnpairedOffset       int64
	history                  contextHistory
	info                     fs.FileInfo
	offset                   int64
	session, project, turnID string
	turn                     int
	records                  map[string]*Call
	skipped                  int
}

func sessionDir(dir string) (string, error) {
	if dir != "" {
		return dir, nil
	}
	if home := os.Getenv("CODEX_HOME"); home != "" {
		return filepath.Join(home, "sessions"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".codex", "sessions"), nil
}

type sessionKeys struct {
	ProjectID  string `json:"projectId,omitempty"`
	SessionKey string `json:"sessionKey,omitempty"`
}

func stableKey(parts ...string) string {
	data, _ := json.Marshal(parts)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func keysForSession(agent, root, session string) sessionKeys {
	root = strings.ReplaceAll(root, `\`, "/")
	for len(root) > 1 && strings.HasSuffix(root, "/") {
		root = root[:len(root)-1]
	}
	project := stableKey("project", root)
	return sessionKeys{project, stableKey("session", agent, project, session)}
}

type sessionObservation struct {
	sessionKeys
	observation
}

type sessionSnapshot struct {
	Context   []sessionObservation `json:"context,omitempty"`
	Source    string               `json:"source"`
	Demo      bool                 `json:"demo"`
	Truncated bool                 `json:"truncated"`
	Calls     []Call               `json:"calls"`
	Skipped   int                  `json:"skipped"`
}

func (s *sessionReader) snapshot(ctx context.Context) (sessionSnapshot, error) {
	return s.scan(ctx, false)
}

func (s *sessionReader) scan(ctx context.Context, background bool) (sessionSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.index != nil {
		select {
		case <-s.index.done:
			s.index.retryable = false
		case <-ctx.Done():
			return sessionSnapshot{}, ctx.Err()
		}
	}
	result := sessionSnapshot{Source: "codex", Calls: []Call{}}
	next := make(map[string]*rollout)
	// A copied rollout can contain the same session and call IDs.
	seen := make(map[string]int)
	histories := make(map[sessionKeys][]observation)
	err := filepath.WalkDir(s.dir, func(path string, entry fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			if path == s.dir {
				return err
			}
			if s.index != nil && s.index.db != nil {
				s.index.retryable = true
			}
			result.Skipped++
			return nil
		}
		if path == s.dir && !entry.IsDir() {
			return errors.New("expected a session directory")
		}
		if !entry.Type().IsRegular() || filepath.Ext(path) != ".jsonl" {
			return nil
		}
		file, err := s.read(ctx, path)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			result.Skipped++
			if s.index == nil || s.index.db == nil {
				return nil
			}
			s.index.retryable = true
			if s.files[path] == nil {
				return nil
			}
			file = s.files[path]
		} else if s.index != nil && s.index.db != nil && !file.stale {
			// A background import must survive the next foreground scan. Keep the
			// displayed notice stable between that scan and the status request,
			// without rearming it on subsequent background scans.
			old := s.files[path]
			if file.rebuilt || file.resumed {
				file.pendingNotice = background
			} else if old != nil && (background || old.pendingNotice) {
				file.resumed, file.rebuilt = old.resumed, old.rebuilt
				file.pendingNotice = background && old.pendingNotice
			}
		}
		next[path] = file
		keys := keysForSession("codex", file.root, file.session)
		if len(file.history.points) > len(histories[keys]) {
			histories[keys] = file.history.points
		}
		result.Skipped += file.skipped
		for id, c := range file.records {
			if c.sessionKeys != keys {
				c.sessionKeys = keys
				c.CallKey = stableKey("call", keys.SessionKey, id)
			}
			call := *c
			if file.stale {
				// A rolled-back rebuild retains metadata, not a valid patch location.
				call.Files = nil
			}
			k := c.CallKey
			if i, ok := seen[k]; ok {
				if result.Calls[i].Pending && !c.Pending {
					result.Calls[i] = call
				}
				continue
			}
			seen[k] = len(result.Calls)
			result.Calls = append(result.Calls, call)
		}
		return nil
	})
	if err != nil {
		if s.index != nil && ctx.Err() == nil {
			s.index.retryable = true
		}
		return result, err
	}
	if s.index != nil && s.index.db != nil {
		// Only retire paths this reader actually saw disappear. A skipped
		// directory, permission error or a different log root is not deletion.
		var removed []string
		for path, old := range s.files {
			if next[path] == nil {
				if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
					removed = append(removed, old.source)
				}
			}
		}
		if len(removed) != 0 {
			if err := s.index.retireSources(ctx, removed); err != nil {
				s.index.retryable = true
				return result, err
			}
		}
	}
	s.files = next
	for keys, points := range histories {
		for _, point := range points {
			result.Context = append(result.Context, sessionObservation{keys, point})
		}
	}
	sort.Slice(result.Calls, func(i, j int) bool {
		a, b := result.Calls[i], result.Calls[j]
		if a.At == b.At {
			return a.CallKey > b.CallKey
		}
		return a.At > b.At
	})
	if s.index != nil && s.index.db != nil {
		s.publish(result)
		if !s.index.retryable {
			s.index.live.LastSuccess = time.Now().UnixMilli()
		}
	}
	return result, nil
}

// Discard oversized records without buffering the rest of a potentially huge line.
const maxRecordBytes = 16 << 20

func (s *sessionReader) read(ctx context.Context, path string) (*rollout, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	previous := s.files[path]
	r := previous
	indexed := s.index != nil && s.index.db != nil
	if r == nil || !os.SameFile(r.info, info) || info.Size() < r.info.Size() ||
		(info.Size() == r.info.Size() && !info.ModTime().Equal(r.info.ModTime())) {
		var generation int64
		if r != nil {
			generation = r.generation + 1
		}
		r = &rollout{records: make(map[string]*Call), project: "未指定项目", generation: generation}
	} else if indexed {
		// A growing file may also be a replacement. Keep the previous
		// generation available until the first new batch actually commits.
		candidate := *previous
		r = &candidate
	}
	r.resumed, r.rebuilt, r.stale = false, false, false
	r.info = info
	if r.offset == info.Size() && (!indexed || r.prefix != nil) {
		return r, nil
	}
	if indexed {
		absolute, err := filepath.Abs(path)
		if err != nil {
			return nil, err
		}
		r.source = stableKey("source", filepath.ToSlash(absolute))
		err = s.ingest(ctx, r, r.source, f)
		if err != nil {
			if r.rebuild && previous != nil {
				r = previous
				r.resumed, r.rebuilt, r.stale = false, false, true
			}
			// The running hash may include the rolled-back batch.
			r.prefix = nil
			s.index.retryable = true
		}
		return r, ctx.Err()
	}
	reader := bufio.NewReaderSize(io.NewSectionReader(f, r.offset, info.Size()-r.offset), 64<<10)
	err = scanLines(ctx, reader, nil, func(line []byte, size int64) error {
		if line == nil || !r.consume(line, &s.nextID) {
			r.skipped++
		}
		r.offset += size
		return nil
	})
	return r, err
}

func scanLines(ctx context.Context, reader *bufio.Reader, prefix hash.Hash, visit func([]byte, int64) error) error {
	var line []byte
	var size int64
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		part, err := reader.ReadSlice('\n')
		if err == io.EOF {
			return nil
		} // retry a partial last record on refresh
		if prefix != nil {
			prefix.Write(part)
		}
		size += int64(len(part))
		if size <= maxRecordBytes {
			line = append(line, part...)
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil {
			return err
		}
		if size > maxRecordBytes {
			line = nil
		}
		if err := visit(line, size); err != nil {
			return err
		}
		size = 0
		line = line[:0]
	}
}

type event struct {
	Timestamp string `json:"timestamp"`
	Type      string `json:"type"`
	Payload   struct {
		Input     json.RawMessage `json:"input"`
		Arguments json.RawMessage `json:"arguments"`
		Changes   json.RawMessage `json:"changes"`
		Success   *bool           `json:"success"`
		Window    int64           `json:"model_context_window"`
		Info      json.RawMessage `json:"info"`
		Usage     json.RawMessage `json:"usage"`
		Response  string          `json:"response_id"`
		Type      string          `json:"type"`
		ID        string          `json:"id"`
		Session   string          `json:"session_id"`
		Cwd       string          `json:"cwd"`
		Turn      string          `json:"turn_id"`
		Name      string          `json:"name"`
		Call      string          `json:"call_id"`
		Output    json.RawMessage `json:"output"`
		Exit      *int            `json:"exit_code"`
		Item      struct {
			Type     string          `json:"type"`
			Changes  json.RawMessage `json:"changes"`
			ID       string          `json:"id"`
			Status   string          `json:"status"`
			Exit     *int            `json:"exit_code"`
			Duration *struct {
				Secs  int64 `json:"secs"`
				Nanos int64 `json:"nanos"`
			} `json:"duration"`
		} `json:"item"`
	} `json:"payload"`
}

func (r *rollout) consume(line []byte, nextID *int64) bool {
	var e event
	if json.Unmarshal(line, &e) != nil {
		return false
	}
	return r.apply(e, line, nextID)
}

func (r *rollout) apply(e event, line []byte, nextID *int64) bool {
	p := e.Payload
	r.observe(e)
	switch e.Type {
	case "session_meta":
		if r.session == "" {
			r.session = p.ID
			if r.session == "" {
				r.session = p.Session
			}
		}
		r.setCwd(p.Cwd)
	case "turn_context":
		if p.Turn == "" || p.Turn != r.turnID {
			r.turn++
			r.turnID = p.Turn
		}
		r.setCwd(p.Cwd)
	case "event_msg":
		// Older logs store patch results as a path map. Newer ones use FileChange items.
		if p.Type == "patch_apply_end" || (p.Type == "item_completed" && p.Item.Type == "FileChange") {
			id := p.Call
			if id == "" {
				id = p.Item.ID
			}
			if r.missingID(id) {
				return true
			}
			if r.session == "" {
				return false
			}
			c := r.records[id]
			if c == nil {
				at, err := time.Parse(time.RFC3339Nano, e.Timestamp)
				if err != nil {
					return false
				}
				*nextID++
				c = &Call{ID: *nextID, Session: r.session, Project: r.project, Agent: "codex", Tool: "apply_patch", Kind: "edit", Turn: r.turn, At: at.UnixMilli()}
				r.records[id] = c
			}
			r.recordPatch(c, e, line)
			state := p.Item.Status
			if p.Success != nil {
				if *p.Success {
					state = "completed"
				} else {
					state = "failed"
				}
			}
			c.finish(nil, state)
			return true
		}
		switch p.Type {
		case "exec_command_end":
			if r.missingID(p.Call) {
				return true
			}
			if c := r.records[p.Call]; c != nil {
				c.finish(p.Exit, "")
			}
		case "item_completed":
			if c := r.records[p.Item.ID]; c != nil {
				c.finish(p.Item.Exit, p.Item.Status)
				if d := p.Item.Duration; d != nil {
					// Invalid optional metadata must not roll back the whole SQLite batch
					// or overwrite a duration already inferred from the output timestamp.
					if ms, ok := durationMillis(c.At, d.Secs, d.Nanos); ok {
						c.Duration = &ms
					}
				}
			}
		}
	case "response_item":
		switch p.Type {
		case "function_call", "custom_tool_call":
			if r.missingID(p.Call) {
				return true
			}
			if r.session == "" || p.Name == "" {
				return false
			}
			if r.records[p.Call] != nil {
				return true
			}
			at, err := time.Parse(time.RFC3339Nano, e.Timestamp)
			if err != nil {
				return false
			}
			*nextID++
			kind := "tool"
			switch p.Name {
			case "apply_patch":
				kind = "edit"
			case "exec_command", "shell_command", "shell":
				kind = "cmd"
			}
			r.records[p.Call] = &Call{ID: *nextID, Session: r.session, Project: r.project, Tool: p.Name, Agent: "codex", Kind: kind, At: at.UnixMilli(), Turn: r.turn, Pending: true}
			if kind == "edit" {
				r.recordPatch(r.records[p.Call], e, line)
			}
		case "function_call_output", "custom_tool_call_output":
			if r.missingID(p.Call) {
				return true
			}
			if c := r.records[p.Call]; c != nil {
				c.completeOutput(p.Output)
				if at, err := time.Parse(time.RFC3339Nano, e.Timestamp); err == nil && c.Duration == nil && at.UnixMilli() >= c.At {
					ms := at.UnixMilli() - c.At
					c.Duration = &ms
				}
			}
		}
	}
	return true
}

func durationMillis(start, secs, nanos int64) (int64, bool) {
	if secs < 0 || nanos < 0 || nanos >= 1e9 {
		return 0, false
	}
	// Both the duration and the derived end timestamp must fit in int64.
	remainder := nanos / 1e6
	limit := math.MaxInt64 - max(start, 0)
	if remainder > limit || secs > (limit-remainder)/1000 {
		return 0, false
	}
	return secs*1000 + remainder, true
}

func (r *rollout) missingID(id string) bool {
	if id != "" {
		return false
	}
	// Bound diagnostics even if every record in a long rollout lacks an ID.
	r.unpairedCount++
	r.lastUnpairedOffset = r.offset
	return true
}

func (r *rollout) setCwd(cwd string) {
	if cwd == "" {
		return
	}
	r.cwd = cwd
	// A later turn may run in a subdirectory of the original project.
	if r.root == "" {
		r.root = cwd
		r.project = projectName(cwd)
	}
}
