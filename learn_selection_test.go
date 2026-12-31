package main

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func selectionFixture() []learningPosition {
	return []learningPosition{
		{ProjectID: "p-shop", ProjectName: "shop", SessionKey: "sk-a", SnippetID: "a1", At: 1000, Turn: 1, Role: "user"},
		{ProjectID: "p-shop", ProjectName: "shop", SessionKey: "sk-a", SnippetID: "a2", At: 2000, Turn: 1, Role: "assistant"},
		{ProjectID: "p-shop", ProjectName: "shop", SessionKey: "sk-b", SnippetID: "b1", At: 1500, Turn: 1, Role: "user"},
		{ProjectID: "p-notes", ProjectName: "notes", SessionKey: "sk-n", SnippetID: "n1", At: 1600, Turn: 1, Role: "user"},
		{ProjectID: "p-shop", ProjectName: "shop", SessionKey: "sk-a", SnippetID: "a3", At: 4000, Turn: 2, Role: "user"},
	}
}

func shopPick(item learningSelectionItem) learningSelectionItem {
	item.ProjectID = "p-shop"
	return item
}

func TestValidateLearningSelectionDedupesAndOrdersPicks(t *testing.T) {
	sel := learningSelection{
		From: 500,
		To:   3000,
		Items: []learningSelectionItem{
			shopPick(learningSelectionItem{SessionKey: "sk-b", SnippetID: "b1"}),
			shopPick(learningSelectionItem{SessionKey: "sk-a", SnippetID: "a2"}),
			shopPick(learningSelectionItem{SessionKey: "sk-b", SnippetID: "b1"}),
			shopPick(learningSelectionItem{SessionKey: "sk-a", SnippetID: "a1"}),
			shopPick(learningSelectionItem{SessionKey: "sk-b", SnippetID: "b1"}),
		},
	}
	got, err := validateLearningSelection(selectionFixture(), sel)
	if err != nil {
		t.Fatalf("validate selection: %v", err)
	}
	if got.Range != (TimeRange{From: 500, To: 3000}) {
		t.Fatalf("range = %+v", got.Range)
	}
	var order []string
	for _, item := range got.Items {
		order = append(order, item.SnippetID)
	}
	if want := []string{"a1", "b1", "a2"}; len(order) != len(want) {
		t.Fatalf("deduped items = %v, want %v", order, want)
	} else {
		for i := range want {
			if order[i] != want[i] {
				t.Fatalf("deduped items = %v, want %v", order, want)
			}
		}
	}
	if len(got.Sessions) != 2 || got.Sessions[0] != "sk-a" || got.Sessions[1] != "sk-b" {
		t.Fatalf("sessions = %v, want [sk-a sk-b]", got.Sessions)
	}
	// The allowed set must be a copy of the listed positions, not the input
	// slice: a pick repeated across requests collapses to one position.
	if got.Items[1].SessionKey != "sk-b" || got.Items[1].Turn != 1 || got.Items[1].Role != "user" {
		t.Fatalf("b1 position = %+v", got.Items[1])
	}
}

func TestValidateLearningSelectionAcceptsPicksAcrossProjects(t *testing.T) {
	// The page can list all projects in one window, so one selection may span
	// projects; each pick still has to name the project it was picked under.
	got, err := validateLearningSelection(selectionFixture(), learningSelection{
		From: 500,
		To:   3000,
		Items: []learningSelectionItem{
			shopPick(learningSelectionItem{SessionKey: "sk-a", SnippetID: "a1"}),
			{ProjectID: "p-notes", SessionKey: "sk-n", SnippetID: "n1"},
		},
	})
	if err != nil {
		t.Fatalf("cross-project selection rejected: %v", err)
	}
	if len(got.Items) != 2 || got.Items[0].SnippetID != "a1" || got.Items[1].SnippetID != "n1" {
		t.Fatalf("items = %+v", got.Items)
	}
	if got.Items[0].ProjectID != "p-shop" || got.Items[1].ProjectID != "p-notes" {
		t.Fatalf("projects = %q, %q", got.Items[0].ProjectID, got.Items[1].ProjectID)
	}
	if len(got.Sessions) != 2 || got.Sessions[0] != "sk-a" || got.Sessions[1] != "sk-n" {
		t.Fatalf("sessions = %v", got.Sessions)
	}
}

func TestValidateLearningSelectionRejectsEmptySelection(t *testing.T) {
	if _, err := validateLearningSelection(selectionFixture(), learningSelection{From: 500, To: 3000}); !errors.Is(err, ErrLearningSelectionEmpty) {
		t.Fatalf("empty items err = %v, want ErrLearningSelectionEmpty", err)
	}
	// Reversed and empty windows are rejected by the shared range rules first.
	if _, err := validateLearningSelection(selectionFixture(), learningSelection{From: 3000, To: 3000, Items: []learningSelectionItem{shopPick(learningSelectionItem{SessionKey: "sk-a", SnippetID: "a1"})}}); !errors.Is(err, ErrRangeReversed) {
		t.Fatalf("reversed window err = %v, want ErrRangeReversed", err)
	}
	if _, err := validateLearningSelection(selectionFixture(), learningSelection{From: -1, To: 3000, Items: []learningSelectionItem{shopPick(learningSelectionItem{SessionKey: "sk-a", SnippetID: "a1"})}}); !errors.Is(err, ErrRangeNegative) {
		t.Fatalf("negative window err = %v, want ErrRangeNegative", err)
	}
}

func TestValidateLearningSelectionRejectsOutOfRangePicks(t *testing.T) {
	cases := []struct {
		name string
		sel  learningSelection
	}{
		{
			name: "snippet from another project",
			sel:  learningSelection{From: 500, To: 3000, Items: []learningSelectionItem{shopPick(learningSelectionItem{SessionKey: "sk-a", SnippetID: "a1"}), {ProjectID: "p-shop", SessionKey: "sk-n", SnippetID: "n1"}}},
		},
		{
			name: "pick claims another project",
			sel:  learningSelection{From: 500, To: 3000, Items: []learningSelectionItem{{ProjectID: "p-notes", SessionKey: "sk-a", SnippetID: "a1"}}},
		},
		{
			name: "pick without a project",
			sel:  learningSelection{From: 500, To: 3000, Items: []learningSelectionItem{{SessionKey: "sk-a", SnippetID: "a1"}}},
		},
		{
			name: "snippet under another session",
			sel:  learningSelection{From: 500, To: 3000, Items: []learningSelectionItem{shopPick(learningSelectionItem{SessionKey: "sk-b", SnippetID: "a1"})}},
		},
		{
			name: "snippet at the excluded end of the window",
			sel:  learningSelection{From: 500, To: 2000, Items: []learningSelectionItem{shopPick(learningSelectionItem{SessionKey: "sk-a", SnippetID: "a1"}), shopPick(learningSelectionItem{SessionKey: "sk-a", SnippetID: "a2"})}},
		},
		{
			name: "snippet before the window starts",
			sel:  learningSelection{From: 1500, To: 3000, Items: []learningSelectionItem{shopPick(learningSelectionItem{SessionKey: "sk-a", SnippetID: "a1"})}},
		},
		{
			name: "unknown snippet id",
			sel:  learningSelection{From: 500, To: 3000, Items: []learningSelectionItem{shopPick(learningSelectionItem{SessionKey: "sk-a", SnippetID: "forged"})}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := validateLearningSelection(selectionFixture(), tc.sel)
			if !errors.Is(err, ErrLearningSelectionOutOfRange) {
				t.Fatalf("err = %v, want ErrLearningSelectionOutOfRange", err)
			}
			if len(got.Items) != 0 || got.Sessions != nil {
				t.Fatalf("rejected selection leaked allowed items: %+v", got)
			}
		})
	}
}

// A rejection names only the offending item index: snippet IDs, session keys
// and project IDs from a stale or forged page are never echoed back.
func TestValidateLearningSelectionErrorHidesRejectedPick(t *testing.T) {
	_, err := validateLearningSelection(selectionFixture(), learningSelection{
		From: 500,
		To:   3000,
		Items: []learningSelectionItem{
			shopPick(learningSelectionItem{SessionKey: "sk-a", SnippetID: "a1"}),
			{ProjectID: "p-secret", SessionKey: "sk-secret", SnippetID: "snippet-secret"},
		},
	})
	if !errors.Is(err, ErrLearningSelectionOutOfRange) {
		t.Fatalf("err = %v, want ErrLearningSelectionOutOfRange", err)
	}
	if !strings.Contains(err.Error(), "item 1") {
		t.Fatalf("err = %q, want index of the rejected item", err)
	}
	for _, secret := range []string{"p-secret", "sk-secret", "snippet-secret", "p-shop", "sk-a", "a1"} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("err %q echoes pick detail %q", err, secret)
		}
	}
}

// Switching project narrows the allowed positions to that project; a pick
// from the previous project is rejected instead of slipping into the preview.
func TestValidateLearningSelectionRejectsPickFromSwitchedProject(t *testing.T) {
	var shopOnly []learningPosition
	for _, p := range selectionFixture() {
		if p.ProjectID == "p-shop" {
			shopOnly = append(shopOnly, p)
		}
	}
	got, err := validateLearningSelection(shopOnly, learningSelection{
		From: 500,
		To:   3000,
		Items: []learningSelectionItem{
			shopPick(learningSelectionItem{SessionKey: "sk-a", SnippetID: "a1"}),
			{ProjectID: "p-notes", SessionKey: "sk-n", SnippetID: "n1"},
		},
	})
	if !errors.Is(err, ErrLearningSelectionOutOfRange) {
		t.Fatalf("err = %v, want ErrLearningSelectionOutOfRange", err)
	}
	if !strings.Contains(err.Error(), "item 1") {
		t.Fatalf("err = %q, want rejected index 1", err)
	}
	if len(got.Items) != 0 || got.Sessions != nil {
		t.Fatalf("rejected selection leaked allowed items: %+v", got)
	}
	// The remaining shop pick on its own still validates against the filtered set.
	got, err = validateLearningSelection(shopOnly, learningSelection{
		From: 500,
		To:   3000,
		Items: []learningSelectionItem{
			shopPick(learningSelectionItem{SessionKey: "sk-a", SnippetID: "a1"}),
		},
	})
	if err != nil {
		t.Fatalf("shop pick rejected after project switch: %v", err)
	}
	if len(got.Items) != 1 || got.Items[0].SnippetID != "a1" || len(got.Sessions) != 1 || got.Sessions[0] != "sk-a" {
		t.Fatalf("filtered allowed set = %+v", got)
	}
}

// Picks are checked against the real positions built from rollout files, not a
// hand-written slice: S1 crosses midnight and only its in-window snippet may be
// previewed, even though the same session also holds an earlier message.
func TestValidateLearningSelectionKeepsOnlyInRangeSnippets(t *testing.T) {
	dir := t.TempDir()
	const cwd = "/synthetic/shop"
	writeRolloutFile(t, dir, "s1.jsonl",
		`{"timestamp":"2026-03-01T15:59:00Z","type":"session_meta","payload":{"id":"s1","cwd":"`+cwd+`"}}`,
		messageLine("2026-03-01T15:59:30Z", "user", "S1 before midnight question"),
		messageLine("2026-03-01T16:01:00Z", "assistant", "S1 after midnight answer"),
	)
	// A duplicate copy of the same rollout collapses on the snippet ID.
	writeRolloutFile(t, dir, "s1-copy.jsonl",
		`{"timestamp":"2026-03-01T15:59:00Z","type":"session_meta","payload":{"id":"s1","cwd":"`+cwd+`"}}`,
		messageLine("2026-03-01T15:59:30Z", "user", "S1 before midnight question"),
		messageLine("2026-03-01T16:01:00Z", "assistant", "S1 after midnight answer"),
	)
	positions, err := buildLearningPositions(t.Context(), dir)
	if err != nil {
		t.Fatalf("build positions: %v", err)
	}
	// [2026-03-02 00:00, 2026-03-03 00:00) in Asia/Shanghai: S1's second message
	// is inside, its first message is not.
	from := mustLocalMS(t, "2026-03-02", "Asia/Shanghai")
	to := mustLocalMS(t, "2026-03-03", "Asia/Shanghai")
	var inRange, beforeMidnight learningPosition
	for _, p := range positions {
		at := time.UnixMilli(p.At).UTC().Format(time.RFC3339)
		switch at {
		case "2026-03-01T16:01:00Z":
			inRange = p
		case "2026-03-01T15:59:30Z":
			beforeMidnight = p
		}
	}
	if inRange.SnippetID == "" || beforeMidnight.SnippetID == "" {
		t.Fatalf("fixture positions missing: %+v", positions)
	}
	if inRange.SessionKey != beforeMidnight.SessionKey || inRange.ProjectID != beforeMidnight.ProjectID {
		t.Fatalf("both messages must share one session and project: %+v vs %+v", inRange, beforeMidnight)
	}
	got, err := validateLearningSelection(positions, learningSelection{
		From: from,
		To:   to,
		Items: []learningSelectionItem{
			{ProjectID: inRange.ProjectID, SessionKey: inRange.SessionKey, SnippetID: inRange.SnippetID},
			{ProjectID: inRange.ProjectID, SessionKey: inRange.SessionKey, SnippetID: inRange.SnippetID},
		},
	})
	if err != nil {
		t.Fatalf("in-range pick rejected: %v", err)
	}
	if len(got.Items) != 1 || got.Items[0].SnippetID != inRange.SnippetID || got.Items[0].Role != "assistant" {
		t.Fatalf("allowed items = %+v, want only the 00:01 assistant snippet", got.Items)
	}
	if len(got.Sessions) != 1 || got.Sessions[0] != inRange.SessionKey {
		t.Fatalf("sessions = %v", got.Sessions)
	}
	// The earlier message of the same session is outside the confirmed window
	// and is rejected even though the session itself is in the list.
	if _, err := validateLearningSelection(positions, learningSelection{
		From: from,
		To:   to,
		Items: []learningSelectionItem{
			{ProjectID: inRange.ProjectID, SessionKey: inRange.SessionKey, SnippetID: inRange.SnippetID},
			{ProjectID: beforeMidnight.ProjectID, SessionKey: beforeMidnight.SessionKey, SnippetID: beforeMidnight.SnippetID},
		},
	}); !errors.Is(err, ErrLearningSelectionOutOfRange) {
		t.Fatalf("pre-midnight pick err = %v, want ErrLearningSelectionOutOfRange", err)
	}
}

func mustLocalMS(t *testing.T, date, zone string) int64 {
	t.Helper()
	loc, err := time.LoadLocation(zone)
	if err != nil {
		t.Fatal(err)
	}
	day, err := time.ParseInLocation("2006-01-02", date, loc)
	if err != nil {
		t.Fatal(err)
	}
	return day.UnixMilli()
}
