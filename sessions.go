package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// Keep only derived metadata and the last complete line offset in memory.
// Requests share a cursor, but their responses never reference mutable calls.
type sessionReader struct {
	dir    string
	mu     sync.Mutex
	files  map[string]*rollout
	nextID int64
}

type rollout struct {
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

type sessionSnapshot struct {
	Source    string `json:"source"`
	Demo      bool   `json:"demo"`
	Truncated bool   `json:"truncated"`
	Calls     []Call `json:"calls"`
	Skipped   int    `json:"skipped"`
}

func (s *sessionReader) snapshot(ctx context.Context) (sessionSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := sessionSnapshot{Source: "codex", Calls: []Call{}}
	next := make(map[string]*rollout)
	// A copied rollout can contain the same session and call IDs.
	type key struct{ session, id string }
	seen := make(map[key]int)
	err := filepath.WalkDir(s.dir, func(path string, entry fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			if path == s.dir {
				return err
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
			return nil
		}
		next[path] = file
		result.Skipped += file.skipped
		for id, c := range file.records {
			k := key{c.Session, id}
			if i, ok := seen[k]; ok {
				if result.Calls[i].Pending && !c.Pending {
					result.Calls[i] = *c
				}
				continue
			}
			seen[k] = len(result.Calls)
			result.Calls = append(result.Calls, *c)
		}
		return nil
	})
	if err != nil {
		return result, err
	}
	s.files = next
	sort.Slice(result.Calls, func(i, j int) bool {
		a, b := result.Calls[i], result.Calls[j]
		if a.At == b.At {
			return a.ID > b.ID
		}
		return a.At > b.At
	})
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
	r := s.files[path]
	if r == nil || !os.SameFile(r.info, info) || info.Size() < r.info.Size() ||
		(info.Size() == r.info.Size() && !info.ModTime().Equal(r.info.ModTime())) {
		r = &rollout{records: make(map[string]*Call), project: "未指定项目"}
	}
	r.info = info
	if r.offset == info.Size() {
		return r, nil
	}
	reader := bufio.NewReaderSize(io.NewSectionReader(f, r.offset, info.Size()-r.offset), 64<<10)
	var line []byte
	var size int64
	for {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		part, err := reader.ReadSlice('\n')
		if err == io.EOF {
			break
		} // retry a partial last record on refresh
		size += int64(len(part))
		if size <= maxRecordBytes {
			line = append(line, part...)
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil {
			return nil, err
		}
		if size > maxRecordBytes || !r.consume(line, &s.nextID) {
			r.skipped++
		}
		r.offset += size
		size = 0
		line = line[:0]
	}
	return r, nil
}

type event struct {
	Timestamp string `json:"timestamp"`
	Type      string `json:"type"`
	Payload   struct {
		Type    string          `json:"type"`
		ID      string          `json:"id"`
		Session string          `json:"session_id"`
		Cwd     string          `json:"cwd"`
		Turn    string          `json:"turn_id"`
		Name    string          `json:"name"`
		Call    string          `json:"call_id"`
		Output  json.RawMessage `json:"output"`
		Exit    *int            `json:"exit_code"`
		Item    struct {
			ID       string `json:"id"`
			Status   string `json:"status"`
			Exit     *int   `json:"exit_code"`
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
	p := e.Payload
	switch e.Type {
	case "session_meta":
		if r.session == "" {
			r.session = p.ID
			if r.session == "" {
				r.session = p.Session
			}
		}
		if p.Cwd != "" {
			r.project = projectName(p.Cwd)
		}
	case "turn_context":
		if p.Turn == "" || p.Turn != r.turnID {
			r.turn++
			r.turnID = p.Turn
		}
		if p.Cwd != "" {
			r.project = projectName(p.Cwd)
		}
	case "event_msg":
		// Enrich an existing tool call only. Nested execution events have their own IDs.
		switch p.Type {
		case "exec_command_end":
			if c := r.records[p.Call]; c != nil {
				c.finish(p.Exit, "")
			}
		case "item_completed":
			if c := r.records[p.Item.ID]; c != nil {
				c.finish(p.Item.Exit, p.Item.Status)
				if d := p.Item.Duration; d != nil {
					ms := d.Secs*1000 + d.Nanos/1e6
					c.Duration = &ms
				}
			}
		}
	case "response_item":
		switch p.Type {
		case "function_call", "custom_tool_call":
			if r.session == "" || p.Call == "" || p.Name == "" {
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
		case "function_call_output", "custom_tool_call_output":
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
