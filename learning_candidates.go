package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The learning index is temporary: it lives only for one candidates request
// and is built after the user picks a range. It records message positions,
// roles, times and content digests, never the message text itself, and
// nothing is written back to SQLite or the session files.
type learningPosition struct {
	ProjectID   string
	ProjectName string
	SessionKey  string
	SnippetID   string
	At          int64
	Turn        int
	Role        string
}

type learningMessagePayload struct {
	Type    string          `json:"type"`
	ID      string          `json:"id"`
	Session string          `json:"session_id"`
	Cwd     string          `json:"cwd"`
	Turn    string          `json:"turn_id"`
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type learningLine struct {
	Timestamp string                 `json:"timestamp"`
	Type      string                 `json:"type"`
	Payload   learningMessagePayload `json:"payload"`
}

type learningCandidateSnippet struct {
	ID   string `json:"id"`
	At   int64  `json:"at"`
	Turn int    `json:"turn"`
	Role string `json:"role"`
}

type learningCandidate struct {
	ProjectID    string                     `json:"projectId"`
	ProjectName  string                     `json:"projectName"`
	SessionKey   string                     `json:"sessionKey"`
	FirstAt      int64                      `json:"firstAt"`
	LastAt       int64                      `json:"lastAt"`
	SnippetCount int                        `json:"snippetCount"`
	Snippets     []learningCandidateSnippet `json:"snippets"`
}

type learningProject struct {
	ProjectID string `json:"projectId"`
	Name      string `json:"name"`
}

type learningCandidatesResponse struct {
	From      int64               `json:"from"`
	To        int64               `json:"to"`
	ProjectID string              `json:"projectId,omitempty"`
	Projects  []learningProject   `json:"projects"`
	Items     []learningCandidate `json:"items"`
	Snippets  int                 `json:"snippets"`
}

// messageText extracts only user/assistant prose for hashing. It accepts the
// plain string and content-part array shapes used by Codex rollouts.
func messageText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var plain string
	if json.Unmarshal(raw, &plain) == nil {
		return plain
	}
	var parts []struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) != nil {
		return ""
	}
	text := make([]string, 0, len(parts))
	for _, part := range parts {
		if part.Text != "" {
			text = append(text, part.Text)
		}
	}
	return strings.Join(text, "\n")
}

// scanLearningFile collects message positions from one rollout. Session ID,
// cwd and turn follow the same first-value rules as the snapshot scanner, but
// the cwd is resolved from the whole file first: a rollout can place its
// first turn_context cwd after the first message, and every message in the
// file must still land in the same project and session.
// learningLineSource records where a message came from so the preview can
// check the file identity and the line digest again before reading its text.
// Scanning keeps only this metadata, never the message body.
type learningLineSource struct {
	Path   string
	Offset int64
	Size   int64
	Digest string
	Info   fs.FileInfo
}

func scanLearningFile(ctx context.Context, path string, visit func(learningPosition)) error {
	_, err := scanLearningFileDetailed(ctx, path, func(p learningPosition, _ learningLineSource) {
		visit(p)
	})
	return err
}

// scanLearningFileDetailed is scanLearningFile plus the raw line location
// metadata. Callers that need text re-read the selected line after checking
// the file identity and digest.
func scanLearningFileDetailed(ctx context.Context, path string, visit func(learningPosition, learningLineSource)) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	reader := bufio.NewReaderSize(f, 64<<10)
	type pendingMessage struct {
		at     int64
		turn   int
		role   string
		digest string
		source learningLineSource
	}
	var session, root, turnID string
	var turn int
	var offset int64
	var messages []pendingMessage
	setCwd := func(cwd string) {
		if root == "" && cwd != "" {
			root = cwd
		}
	}
	err = scanLines(ctx, reader, nil, func(line []byte, size int64) error {
		lineOffset := offset
		offset += size
		if line == nil {
			return nil
		}
		var e learningLine
		if json.Unmarshal(line, &e) != nil {
			return nil
		}
		p := e.Payload
		switch e.Type {
		case "session_meta":
			if session == "" {
				session = p.ID
				if session == "" {
					session = p.Session
				}
			}
			setCwd(p.Cwd)
		case "turn_context":
			if p.Turn == "" || p.Turn != turnID {
				turn++
				turnID = p.Turn
			}
			setCwd(p.Cwd)
		case "response_item":
			if p.Type != "message" || (p.Role != "user" && p.Role != "assistant") {
				return nil
			}
			text := messageText(p.Content)
			if strings.TrimSpace(text) == "" {
				return nil
			}
			at, err := time.Parse(time.RFC3339Nano, e.Timestamp)
			if err != nil {
				return nil
			}
			digest := sha256.Sum256([]byte(text))
			raw := sha256.Sum256(line)
			messages = append(messages, pendingMessage{
				at:     at.UnixMilli(),
				turn:   turn,
				role:   p.Role,
				digest: hex.EncodeToString(digest[:]),
				source: learningLineSource{Path: path, Offset: lineOffset, Size: size, Digest: hex.EncodeToString(raw[:]), Info: info},
			})
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if session == "" {
		return "", nil
	}
	keys := keysForSession("codex", root, session)
	name := "未指定项目"
	if root != "" {
		name = projectName(root)
	}
	for _, m := range messages {
		visit(learningPosition{
			ProjectID:   keys.ProjectID,
			ProjectName: name,
			SessionKey:  keys.SessionKey,
			SnippetID:   stableKey("snippet", keys.SessionKey, strconv.Itoa(m.turn), strconv.FormatInt(m.at, 10), m.role, m.digest),
			At:          m.at,
			Turn:        m.turn,
			Role:        m.role,
		}, m.source)
	}
	return session, nil
}

// buildLearningPositions walks the session directory on demand and returns
// deduplicated message positions. Repeated copies of a session collapse on
// the snippet ID derived from its content, time, role and turn.
func buildLearningPositions(ctx context.Context, dir string) ([]learningPosition, error) {
	seen := map[string]learningPosition{}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			if path == dir {
				return err
			}
			return nil
		}
		if path == dir {
			if !entry.IsDir() {
				return os.ErrInvalid
			}
			return nil
		}
		if !entry.Type().IsRegular() || filepath.Ext(path) != ".jsonl" {
			return nil
		}
		// A single unreadable rollout must not hide positions from the rest.
		_ = scanLearningFile(ctx, path, func(p learningPosition) {
			if _, ok := seen[p.SnippetID]; !ok {
				seen[p.SnippetID] = p
			}
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := make([]learningPosition, 0, len(seen))
	for _, p := range seen {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].At == out[j].At {
			return out[i].SnippetID < out[j].SnippetID
		}
		return out[i].At < out[j].At
	})
	return out, nil
}

// buildLearningCandidates filters message positions to [from, to), groups
// them by session and returns snippets ordered by message time.
func buildLearningCandidates(positions []learningPosition, rng TimeRange, projectID string) ([]learningCandidate, []learningProject, int) {
	bySession := map[string]*learningCandidate{}
	for _, p := range positions {
		if !rng.Contains(p.At) {
			continue
		}
		item := bySession[p.SessionKey]
		if item == nil {
			item = &learningCandidate{
				ProjectID:   p.ProjectID,
				ProjectName: p.ProjectName,
				SessionKey:  p.SessionKey,
				FirstAt:     p.At,
				LastAt:      p.At,
			}
			bySession[p.SessionKey] = item
		}
		item.SnippetCount++
		item.FirstAt = min(item.FirstAt, p.At)
		item.LastAt = max(item.LastAt, p.At)
		item.Snippets = append(item.Snippets, learningCandidateSnippet{ID: p.SnippetID, At: p.At, Turn: p.Turn, Role: p.Role})
	}
	items := make([]learningCandidate, 0, len(bySession))
	projects := map[string]learningProject{}
	for _, item := range bySession {
		sort.Slice(item.Snippets, func(i, j int) bool {
			if item.Snippets[i].At == item.Snippets[j].At {
				return item.Snippets[i].ID < item.Snippets[j].ID
			}
			return item.Snippets[i].At < item.Snippets[j].At
		})
		projects[item.ProjectID] = learningProject{ProjectID: item.ProjectID, Name: item.ProjectName}
		items = append(items, *item)
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].FirstAt == items[j].FirstAt {
			return items[i].SessionKey < items[j].SessionKey
		}
		return items[i].FirstAt < items[j].FirstAt
	})
	allProjects := make([]learningProject, 0, len(projects))
	for _, project := range projects {
		allProjects = append(allProjects, project)
	}
	sort.Slice(allProjects, func(i, j int) bool {
		if allProjects[i].Name == allProjects[j].Name {
			return allProjects[i].ProjectID < allProjects[j].ProjectID
		}
		return allProjects[i].Name < allProjects[j].Name
	})
	total := 0
	filtered := make([]learningCandidate, 0, len(items))
	for _, item := range items {
		if projectID != "" && item.ProjectID != projectID {
			continue
		}
		filtered = append(filtered, item)
		total += item.SnippetCount
	}
	return filtered, allProjects, total
}

func registerLearningRoutes(mux *http.ServeMux, sessions *sessionReader) {
	previews := newLearningPreviewStore()
	mux.HandleFunc("POST /api/learning/preview", func(w http.ResponseWriter, r *http.Request) {
		serveLearningPreview(w, r, sessions, previews)
	})
	mux.HandleFunc("DELETE /api/learning/preview/{id}", func(w http.ResponseWriter, r *http.Request) {
		serveLearningPreviewCancel(w, r, previews)
	})
	mux.HandleFunc("GET /api/learning/candidates", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		fail := func(status int, message string) {
			w.WriteHeader(status)
			json.NewEncoder(w).Encode(map[string]string{"error": message})
		}
		q := r.URL.Query()
		from, fromErr := strconv.ParseInt(q.Get("from"), 10, 64)
		to, toErr := strconv.ParseInt(q.Get("to"), 10, 64)
		if fromErr != nil || toErr != nil {
			fail(http.StatusBadRequest, "from and to are required Unix milliseconds")
			return
		}
		rng, err := NewTimeRange(from, to)
		if err != nil {
			fail(http.StatusBadRequest, "invalid time range")
			return
		}
		if sessions == nil || sessions.dir == "" {
			fail(http.StatusServiceUnavailable, "learning index unavailable")
			return
		}
		positions, err := buildLearningPositions(r.Context(), sessions.dir)
		if err != nil {
			if r.Context().Err() != nil {
				return
			}
			fail(http.StatusServiceUnavailable, "learning index unavailable")
			return
		}
		projectID := q.Get("projectId")
		items, projects, total := buildLearningCandidates(positions, rng, projectID)
		json.NewEncoder(w).Encode(learningCandidatesResponse{
			From:      rng.From,
			To:        rng.To,
			ProjectID: projectID,
			Projects:  projects,
			Items:     items,
			Snippets:  total,
		})
	})
}
