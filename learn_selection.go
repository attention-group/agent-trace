package main

import (
	"errors"
	"fmt"
	"sort"
)

// A learning selection names the exact snippets the user wants to preview.
// The page expands session checkboxes and per-snippet exclusions into picks
// before sending them; every pick carries its own project and session, and
// the picks travel with the confirmed window. The server never assumes the
// picks still belong to that window: the same validation runs for the preview
// request, which re-reads the sources for these picks.
type learningSelectionItem struct {
	ProjectID  string `json:"projectId"`
	SessionKey string `json:"sessionKey"`
	SnippetID  string `json:"snippetId"`
}

type learningSelection struct {
	From  int64                   `json:"from"`
	To    int64                   `json:"to"`
	Items []learningSelectionItem `json:"items"`
}

var (
	// ErrLearningSelectionEmpty reports a selection that leaves nothing to
	// preview once duplicates collapse.
	ErrLearningSelectionEmpty = errors.New("learning selection is empty")
	// ErrLearningSelectionOutOfRange reports a pick whose project, session,
	// time or snippet does not belong to the confirmed window.
	ErrLearningSelectionOutOfRange = errors.New("learning selection item is outside the confirmed range")
)

// validatedLearningSelection is the allowed set: deduplicated positions that
// were on screen for the confirmed window, ordered by message time then
// session and snippet. Sessions lists the distinct session keys in that same
// order so the preview can group snippets without re-deriving them.
type validatedLearningSelection struct {
	Range    TimeRange
	Items    []learningPosition
	Sessions []string
}

// validateLearningSelection checks each pick against the positions that the
// confirmed window allows. Identical picks collapse to the first occurrence;
// any pick that names another project, another session, a moment outside
// [from, to) or an unknown snippet is rejected instead of being dropped, so a
// stale page cannot preview material outside its range.
func validateLearningSelection(positions []learningPosition, sel learningSelection) (validatedLearningSelection, error) {
	rng, err := NewTimeRange(sel.From, sel.To)
	if err != nil {
		return validatedLearningSelection{}, err
	}
	if len(sel.Items) == 0 {
		return validatedLearningSelection{}, ErrLearningSelectionEmpty
	}
	allowed := make(map[string]learningPosition, len(positions))
	for _, p := range positions {
		if !rng.Contains(p.At) {
			continue
		}
		if _, ok := allowed[p.SnippetID]; !ok {
			allowed[p.SnippetID] = p
		}
	}
	out := validatedLearningSelection{
		Range: rng,
		Items: make([]learningPosition, 0, len(sel.Items)),
	}
	seen := make(map[string]bool, len(sel.Items))
	for i, item := range sel.Items {
		p, ok := allowed[item.SnippetID]
		if !ok || p.ProjectID != item.ProjectID || p.SessionKey != item.SessionKey {
			// The error never echoes the snippet ID, session key or project:
			// the caller only learns which position was rejected.
			return validatedLearningSelection{}, fmt.Errorf("%w: item %d", ErrLearningSelectionOutOfRange, i)
		}
		if seen[item.SnippetID] {
			continue
		}
		seen[item.SnippetID] = true
		out.Items = append(out.Items, p)
	}
	if len(out.Items) == 0 {
		return validatedLearningSelection{}, ErrLearningSelectionEmpty
	}
	sort.SliceStable(out.Items, func(i, j int) bool {
		if out.Items[i].At != out.Items[j].At {
			return out.Items[i].At < out.Items[j].At
		}
		if out.Items[i].SessionKey != out.Items[j].SessionKey {
			return out.Items[i].SessionKey < out.Items[j].SessionKey
		}
		return out.Items[i].SnippetID < out.Items[j].SnippetID
	})
	listed := make(map[string]bool, len(out.Items))
	for _, p := range out.Items {
		if listed[p.SessionKey] {
			continue
		}
		listed[p.SessionKey] = true
		out.Sessions = append(out.Sessions, p.SessionKey)
	}
	return out, nil
}
