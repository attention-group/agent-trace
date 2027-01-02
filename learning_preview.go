package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// ErrLearningSourceChanged reports a preview selection whose sources no longer
// match what was listed: the file, line digest or snippet set moved on, so the
// page has to re-confirm the selection instead of showing stale text.
var ErrLearningSourceChanged = errors.New("learning preview sources changed")

// ErrLearningPreviewInvalid reports a previewId that can no longer be used to
// confirm or generate: it was cancelled, expired, issued for another target or
// selection, or its stored content no longer matches the digest taken when the
// preview was built. The page has to request a fresh preview.
var ErrLearningPreviewInvalid = errors.New("learning preview is no longer valid")

const (
	learningPreviewTarget = "offline-mock"
	learningPreviewTTL    = 10 * time.Minute
	learningPreviewMax    = 64
	learningPreviewRunes  = 2000
	learningPreviewBody   = 1 << 20
)

// learningPreviewSnippet is one redacted message shown before a local report.
// It never carries the raw source path, line offset or full patch.
type learningPreviewSnippet struct {
	ProjectID   string `json:"projectId"`
	ProjectName string `json:"projectName"`
	SessionKey  string `json:"sessionKey"`
	SnippetID   string `json:"snippetId"`
	At          int64  `json:"at"`
	Turn        int    `json:"turn"`
	Role        string `json:"role"`
	Text        string `json:"text"`
	Redacted    bool   `json:"redacted"`
	Truncated   bool   `json:"truncated"`
}

type learningPreviewResponse struct {
	PreviewID       string                   `json:"previewId"`
	From            int64                    `json:"from"`
	To              int64                    `json:"to"`
	Target          string                   `json:"target"`
	SelectionDigest string                   `json:"selectionDigest"`
	Sessions        []string                 `json:"sessions"`
	Snippets        []learningPreviewSnippet `json:"snippets"`
	ModelCalls      int                      `json:"modelCalls"`
	ExpiresAt       int64                    `json:"expiresAt"`
}

// learningPreviewRequest is the preview body: the same selection the page
// sends for candidates, plus an optional target. Only the local offline mock
// is accepted; omitting target keeps the default.
type learningPreviewRequest struct {
	From   int64                   `json:"from"`
	To     int64                   `json:"to"`
	Items  []learningSelectionItem `json:"items"`
	Target string                  `json:"target,omitempty"`
}

func (r learningPreviewRequest) selection() learningSelection {
	return learningSelection{From: r.From, To: r.To, Items: r.Items}
}

func (r learningPreviewRequest) resolvedTarget() (string, bool) {
	if r.Target == "" {
		return learningPreviewTarget, true
	}
	return r.Target, r.Target == learningPreviewTarget
}

// learningPreviewEntry lives only in memory for a short time. It keeps the
// confirmed selection digest, target and content digest together with the
// already redacted snippets, never raw source text; a later report request
// must present the same previewId before anything is generated.
type learningPreviewEntry struct {
	From          int64
	To            int64
	Digest        string
	Target        string
	ContentDigest string
	Items         []learningSelectionItem
	Sessions      []string
	Snippets      []learningPreviewSnippet
	Expires       time.Time
}

type learningPreviewStore struct {
	mu      sync.Mutex
	entries map[string]learningPreviewEntry
	now     func() time.Time
}

func newLearningPreviewStore() *learningPreviewStore {
	return &learningPreviewStore{entries: map[string]learningPreviewEntry{}, now: time.Now}
}

func (s *learningPreviewStore) put(entry learningPreviewEntry) (string, time.Time, bool) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", time.Time{}, false
	}
	id := hex.EncodeToString(raw[:])
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for key, existing := range s.entries {
		if !existing.Expires.After(now) {
			delete(s.entries, key)
		}
	}
	for len(s.entries) >= learningPreviewMax {
		var oldestKey string
		var oldest time.Time
		for key, existing := range s.entries {
			if oldestKey == "" || existing.Expires.Before(oldest) {
				oldestKey, oldest = key, existing.Expires
			}
		}
		delete(s.entries, oldestKey)
	}
	expires := now.Add(learningPreviewTTL)
	entry.Expires = expires
	s.entries[id] = entry
	return id, expires, true
}

func (s *learningPreviewStore) get(id string) (learningPreviewEntry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.entries[id]
	if !ok {
		return learningPreviewEntry{}, false
	}
	if !entry.Expires.After(s.now()) {
		delete(s.entries, id)
		return learningPreviewEntry{}, false
	}
	return entry, true
}

// cancel drops a previewId so it can no longer be confirmed or used for a
// report. It reports whether the preview was still held and unexpired; a
// cancelled or unknown id behaves the same from then on.
func (s *learningPreviewStore) cancel(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.entries[id]
	if !ok {
		return false
	}
	delete(s.entries, id)
	return entry.Expires.After(s.now())
}

type learningPreviewHit struct {
	Position learningPosition
	Source   learningLineSource
}

// buildLearningPreviewHits walks the session directory the same way the
// candidates query does, but keeps only the line location metadata for the
// positions it finds. Message text is never retained here; selected lines are
// re-read and verified before redaction. Nothing is cached between requests.
func buildLearningPreviewHits(ctx context.Context, dir string) (map[string]learningPreviewHit, error) {
	hits := map[string]learningPreviewHit{}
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
		_, _ = scanLearningFileDetailed(ctx, path, func(p learningPosition, source learningLineSource) {
			if _, ok := hits[p.SnippetID]; ok {
				return
			}
			hits[p.SnippetID] = learningPreviewHit{Position: p, Source: source}
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return hits, nil
}

// verifyLearningPreviewHit re-reads the exact line from disk, checks the
// opened file identity and digest, then rebuilds the snippet ID from the
// parsed message and returns the verified text. A replaced or rewritten source
// fails here even if a snippet ID happened to be reused.
func verifyLearningPreviewHit(hit learningPreviewHit) (string, error) {
	f, err := os.Open(hit.Source.Path)
	if err != nil {
		return "", ErrLearningSourceChanged
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || hit.Source.Info == nil || !os.SameFile(hit.Source.Info, info) {
		return "", ErrLearningSourceChanged
	}
	if hit.Source.Size <= 0 || hit.Source.Offset < 0 {
		return "", ErrLearningSourceChanged
	}
	line := make([]byte, hit.Source.Size)
	if _, err := f.ReadAt(line, hit.Source.Offset); err != nil {
		return "", ErrLearningSourceChanged
	}
	raw := sha256.Sum256(line)
	if hex.EncodeToString(raw[:]) != hit.Source.Digest {
		return "", ErrLearningSourceChanged
	}
	var e learningLine
	if json.Unmarshal(line, &e) != nil {
		return "", ErrLearningSourceChanged
	}
	text := messageText(e.Payload.Content)
	if strings.TrimSpace(text) == "" {
		return "", ErrLearningSourceChanged
	}
	digest := sha256.Sum256([]byte(text))
	p := hit.Position
	want := stableKey("snippet", p.SessionKey, strconv.Itoa(p.Turn), strconv.FormatInt(p.At, 10), p.Role, hex.EncodeToString(digest[:]))
	if want != p.SnippetID {
		return "", ErrLearningSourceChanged
	}
	at, err := time.Parse(time.RFC3339Nano, e.Timestamp)
	if err != nil || at.UnixMilli() != p.At {
		return "", ErrLearningSourceChanged
	}
	return text, nil
}

var (
	learningFencePattern           = regexp.MustCompile("(?s)```.*?```|~~~.*?~~~")
	learningPrivateKeyBlockPattern = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	learningPrivateKeyStart        = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`)
	learningPrivateKeyEnd          = regexp.MustCompile(`-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	learningPatchStart             = regexp.MustCompile(`^\s*\*\*\* Begin Patch\b`)
	learningPatchEnd               = regexp.MustCompile(`^\s*\*\*\* End Patch\b`)
	learningKeyPatterns            = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\b(bearer\s+)[A-Za-z0-9._~+/=-]{8,}`),
		regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{8,}\b`),
		regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{8,}\b`),
		regexp.MustCompile(`\bAKIA[0-9A-Z]{12,}\b`),
		regexp.MustCompile(`(?i)\b(api[_-]?key|token|secret|password|passwd|authorization)\s*[:=]\s*["']?[^\s"',;]{4,}["']?`),
	}
	learningDiffHeadPattern   = regexp.MustCompile(`^(diff --git |@@ |--- [ab]/|\+\+\+ [ab]/)`)
	learningCommandPattern    = regexp.MustCompile(`^(Exit code:|Process exited with code|\$ )`)
	learningCommandOutputHead = regexp.MustCompile(`^Command output:`)
)

// redactLearningText drops content that must not reach a preview: fenced code
// blocks (complete or unclosed), private key blocks and native patch blocks
// (unclosed ones are hidden to the end), multi-line command output until the
// next blank line, unified diff hunks, single-line command result markers and
// common credential shapes. It reports whether anything was removed or
// replaced.
func redactLearningText(text string) (string, bool) {
	changed := false
	cleaned := learningFencePattern.ReplaceAllStringFunc(text, func(string) string {
		changed = true
		return "[已移除代码块]"
	})
	cleaned = learningPrivateKeyBlockPattern.ReplaceAllStringFunc(cleaned, func(string) string {
		changed = true
		return "[已移除凭据]"
	})
	lines := strings.Split(cleaned, "\n")
	out := make([]string, 0, len(lines))
	appendMarker := func(marker string) {
		if len(out) == 0 || out[len(out)-1] != marker {
			out = append(out, marker)
		}
	}
	inFence, inKey, inPatch, inCommand, inDiff := false, false, false, false, false
	for _, line := range lines {
		if inFence {
			changed = true
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
				inFence = false
			}
			continue
		}
		if inKey {
			changed = true
			if learningPrivateKeyEnd.MatchString(line) {
				inKey = false
			}
			continue
		}
		if inPatch {
			changed = true
			if learningPatchEnd.MatchString(line) {
				inPatch = false
			}
			continue
		}
		if inCommand {
			if strings.TrimSpace(line) == "" {
				inCommand = false
				out = append(out, line)
				continue
			}
			changed = true
			continue
		}
		if learningDiffHeadPattern.MatchString(line) {
			inDiff = true
			changed = true
			appendMarker("[已移除补丁]")
			continue
		}
		if inDiff {
			if strings.HasPrefix(line, "+") || strings.HasPrefix(line, "-") || strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\\") {
				changed = true
				continue
			}
			inDiff = false
		}
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			changed = true
			inFence = true
			appendMarker("[已移除代码块]")
			continue
		}
		if learningPrivateKeyStart.MatchString(line) {
			changed = true
			if !learningPrivateKeyEnd.MatchString(line) {
				inKey = true
			}
			appendMarker("[已移除凭据]")
			continue
		}
		if learningPatchStart.MatchString(line) {
			changed = true
			if !learningPatchEnd.MatchString(line) {
				inPatch = true
			}
			appendMarker("[已移除补丁]")
			continue
		}
		if learningCommandOutputHead.MatchString(line) {
			changed = true
			inCommand = true
			appendMarker("[已移除命令结果]")
			continue
		}
		if learningCommandPattern.MatchString(line) {
			changed = true
			appendMarker("[已移除命令结果]")
			continue
		}
		current := line
		for _, pattern := range learningKeyPatterns {
			if pattern.MatchString(current) {
				changed = true
				current = pattern.ReplaceAllString(current, "[已移除凭据]")
			}
		}
		out = append(out, current)
	}
	result := strings.TrimSpace(strings.Join(out, "\n"))
	return result, changed
}

func truncateLearningText(text string, limit int) (string, bool) {
	if utf8.RuneCountInString(text) <= limit {
		return text, false
	}
	runes := []rune(text)
	return string(runes[:limit]) + "…", true
}

// learningSelectionDigest summarizes the confirmed window and ordered picks.
// It is stored with the in-memory preview instead of any raw text.
func learningSelectionDigest(rng TimeRange, items []learningPosition) string {
	type item struct {
		ProjectID  string `json:"projectId"`
		SessionKey string `json:"sessionKey"`
		SnippetID  string `json:"snippetId"`
	}
	payload := struct {
		From  int64  `json:"from"`
		To    int64  `json:"to"`
		Items []item `json:"items"`
	}{From: rng.From, To: rng.To}
	for _, p := range items {
		payload.Items = append(payload.Items, item{p.ProjectID, p.SessionKey, p.SnippetID})
	}
	data, _ := json.Marshal(payload)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// learningPreviewContentDigest binds a previewId to the exact redacted
// snippets shown to the user: target, selection digest and every snippet's
// identity, flags and text. Recomputing it before generation catches a stored
// entry that no longer matches what was confirmed.
func learningPreviewContentDigest(target, selectionDigest string, snippets []learningPreviewSnippet) string {
	type item struct {
		ProjectID  string `json:"projectId"`
		SessionKey string `json:"sessionKey"`
		SnippetID  string `json:"snippetId"`
		At         int64  `json:"at"`
		Turn       int    `json:"turn"`
		Role       string `json:"role"`
		Text       string `json:"text"`
		Redacted   bool   `json:"redacted"`
		Truncated  bool   `json:"truncated"`
	}
	payload := struct {
		Target          string `json:"target"`
		SelectionDigest string `json:"selectionDigest"`
		Snippets        []item `json:"snippets"`
	}{Target: target, SelectionDigest: selectionDigest}
	for _, s := range snippets {
		payload.Snippets = append(payload.Snippets, item{
			ProjectID: s.ProjectID, SessionKey: s.SessionKey, SnippetID: s.SnippetID,
			At: s.At, Turn: s.Turn, Role: s.Role, Text: s.Text, Redacted: s.Redacted, Truncated: s.Truncated,
		})
	}
	data, _ := json.Marshal(payload)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// verifyLearningPreviewForGeneration re-checks a stored preview right before a
// report is generated: the previewId must still be held for the offline-mock
// target and the same selection, its content digest must match the redacted
// snippets that were shown, and every snippet must still read back from its
// source to the same text. When a selection is supplied it must name exactly
// the confirmed picks. A missing, cancelled or expired preview returns
// ErrLearningPreviewInvalid; changed material returns ErrLearningSourceChanged
// so the page has to preview and confirm again.
func verifyLearningPreviewForGeneration(ctx context.Context, dir string, store *learningPreviewStore, id, target string, sel *learningSelection) (learningPreviewEntry, error) {
	if store == nil || id == "" {
		return learningPreviewEntry{}, ErrLearningPreviewInvalid
	}
	entry, ok := store.get(id)
	if !ok {
		return learningPreviewEntry{}, ErrLearningPreviewInvalid
	}
	if target == "" {
		target = learningPreviewTarget
	}
	if entry.Target != learningPreviewTarget || target != entry.Target {
		return learningPreviewEntry{}, ErrLearningPreviewInvalid
	}
	if entry.Digest == "" || entry.ContentDigest == "" ||
		learningPreviewContentDigest(entry.Target, entry.Digest, entry.Snippets) != entry.ContentDigest {
		return learningPreviewEntry{}, ErrLearningPreviewInvalid
	}
	if len(entry.Items) == 0 || len(entry.Snippets) != len(entry.Items) {
		return learningPreviewEntry{}, ErrLearningPreviewInvalid
	}
	stored := make([]learningPosition, 0, len(entry.Items))
	for _, item := range entry.Items {
		stored = append(stored, learningPosition{ProjectID: item.ProjectID, SessionKey: item.SessionKey, SnippetID: item.SnippetID})
	}
	if learningSelectionDigest(TimeRange{From: entry.From, To: entry.To}, stored) != entry.Digest {
		return learningPreviewEntry{}, ErrLearningPreviewInvalid
	}
	if sel != nil {
		positions := make([]learningPosition, 0, len(entry.Snippets))
		for _, s := range entry.Snippets {
			positions = append(positions, learningPosition{
				ProjectID: s.ProjectID, ProjectName: s.ProjectName, SessionKey: s.SessionKey,
				SnippetID: s.SnippetID, At: s.At, Turn: s.Turn, Role: s.Role,
			})
		}
		validated, err := validateLearningSelection(positions, *sel)
		if err != nil {
			return learningPreviewEntry{}, ErrLearningPreviewInvalid
		}
		if validated.Range.From != entry.From || validated.Range.To != entry.To ||
			learningSelectionDigest(validated.Range, validated.Items) != entry.Digest {
			return learningPreviewEntry{}, ErrLearningPreviewInvalid
		}
	}
	if dir == "" {
		return learningPreviewEntry{}, ErrLearningSourceChanged
	}
	hits, err := buildLearningPreviewHits(ctx, dir)
	if err != nil {
		return learningPreviewEntry{}, err
	}
	for _, s := range entry.Snippets {
		hit, ok := hits[s.SnippetID]
		if !ok || hit.Position.ProjectID != s.ProjectID || hit.Position.SessionKey != s.SessionKey {
			return learningPreviewEntry{}, ErrLearningSourceChanged
		}
		raw, err := verifyLearningPreviewHit(hit)
		if err != nil {
			return learningPreviewEntry{}, err
		}
		text, redacted := redactLearningText(raw)
		text, truncated := truncateLearningText(text, learningPreviewRunes)
		if text != s.Text || redacted != s.Redacted || truncated != s.Truncated {
			return learningPreviewEntry{}, ErrLearningSourceChanged
		}
	}
	// The preview can be cancelled or expire while source files are being
	// re-read. Check the current store entry against the clock and binding
	// again before releasing it for generation.
	current, ok := store.get(id)
	if !ok || current.Target != entry.Target || current.From != entry.From || current.To != entry.To ||
		current.Digest != entry.Digest || current.ContentDigest != entry.ContentDigest ||
		learningPreviewContentDigest(current.Target, current.Digest, current.Snippets) != current.ContentDigest {
		return learningPreviewEntry{}, ErrLearningPreviewInvalid
	}
	return entry, nil
}

func buildLearningPreview(ctx context.Context, dir string, sel learningSelection) (learningPreviewResponse, error) {
	hits, err := buildLearningPreviewHits(ctx, dir)
	if err != nil {
		return learningPreviewResponse{}, err
	}
	positions := make([]learningPosition, 0, len(hits))
	for _, hit := range hits {
		positions = append(positions, hit.Position)
	}
	validated, err := validateLearningSelection(positions, sel)
	if err != nil {
		if errors.Is(err, ErrLearningSelectionOutOfRange) {
			return learningPreviewResponse{}, ErrLearningSourceChanged
		}
		return learningPreviewResponse{}, err
	}
	snippets := make([]learningPreviewSnippet, 0, len(validated.Items))
	for _, p := range validated.Items {
		hit, ok := hits[p.SnippetID]
		if !ok || hit.Position.ProjectID != p.ProjectID || hit.Position.SessionKey != p.SessionKey {
			return learningPreviewResponse{}, ErrLearningSourceChanged
		}
		raw, err := verifyLearningPreviewHit(hit)
		if err != nil {
			return learningPreviewResponse{}, err
		}
		text, redacted := redactLearningText(raw)
		text, truncated := truncateLearningText(text, learningPreviewRunes)
		snippets = append(snippets, learningPreviewSnippet{
			ProjectID:   p.ProjectID,
			ProjectName: p.ProjectName,
			SessionKey:  p.SessionKey,
			SnippetID:   p.SnippetID,
			At:          p.At,
			Turn:        p.Turn,
			Role:        p.Role,
			Text:        text,
			Redacted:    redacted,
			Truncated:   truncated,
		})
	}
	return learningPreviewResponse{
		From:            validated.Range.From,
		To:              validated.Range.To,
		Target:          learningPreviewTarget,
		SelectionDigest: learningSelectionDigest(validated.Range, validated.Items),
		Sessions:        validated.Sessions,
		Snippets:        snippets,
		ModelCalls:      0,
	}, nil
}

func serveLearningPreview(w http.ResponseWriter, r *http.Request, sessions *sessionReader, store *learningPreviewStore) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	fail := func(status int, code, message string) {
		w.WriteHeader(status)
		body := map[string]string{"error": message}
		if code != "" {
			body["code"] = code
		}
		json.NewEncoder(w).Encode(body)
	}
	if sessions == nil || sessions.dir == "" {
		fail(http.StatusServiceUnavailable, "", "learning index unavailable")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, learningPreviewBody)
	var request learningPreviewRequest
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		fail(http.StatusBadRequest, "", "invalid selection payload")
		return
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		fail(http.StatusBadRequest, "", "invalid selection payload")
		return
	}
	target, ok := request.resolvedTarget()
	if !ok {
		fail(http.StatusBadRequest, "target", "仅支持 offline-mock 目标。")
		return
	}
	preview, err := buildLearningPreview(r.Context(), sessions.dir, request.selection())
	if err != nil {
		switch {
		case errors.Is(err, ErrLearningSourceChanged):
			fail(http.StatusConflict, "reselect", "选区与当前来源不一致，请重新选择片段。")
		case errors.Is(err, ErrLearningSelectionEmpty), errors.Is(err, ErrRangeNegative), errors.Is(err, ErrRangeReversed):
			fail(http.StatusBadRequest, "", "invalid selection payload")
		default:
			if r.Context().Err() != nil {
				return
			}
			fail(http.StatusServiceUnavailable, "", "learning index unavailable")
		}
		return
	}
	preview.Target = target
	items := make([]learningSelectionItem, 0, len(preview.Snippets))
	for _, snippet := range preview.Snippets {
		items = append(items, learningSelectionItem{
			ProjectID:  snippet.ProjectID,
			SessionKey: snippet.SessionKey,
			SnippetID:  snippet.SnippetID,
		})
	}
	id, expires, ok := store.put(learningPreviewEntry{
		From:          preview.From,
		To:            preview.To,
		Digest:        preview.SelectionDigest,
		Target:        target,
		ContentDigest: learningPreviewContentDigest(target, preview.SelectionDigest, preview.Snippets),
		Items:         items,
		Sessions:      preview.Sessions,
		Snippets:      preview.Snippets,
	})
	if !ok {
		fail(http.StatusServiceUnavailable, "", "preview unavailable")
		return
	}
	preview.PreviewID = id
	preview.ExpiresAt = expires.UnixMilli()
	json.NewEncoder(w).Encode(preview)
}

// serveLearningPreviewCancel drops a previewId so a cancelled or superseded
// preview can no longer be confirmed or generate a report. It is idempotent:
// an unknown, expired or already cancelled id reports cancelled=false.
func serveLearningPreviewCancel(w http.ResponseWriter, r *http.Request, store *learningPreviewStore) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	id := r.PathValue("id")
	cancelled := false
	if store != nil && id != "" {
		cancelled = store.cancel(id)
	}
	json.NewEncoder(w).Encode(map[string]bool{"cancelled": cancelled})
}
