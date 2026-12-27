package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestExampleLoginContextTrend(t *testing.T) {
	s := &sessionReader{dir: "demo/codex"}
	snap, err := s.snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	trend := analyzeContextTrend(snap.Context)

	if trend.Metrics.ValidPoints != 7 || trend.Metrics.Compactions != 1 {
		t.Fatalf("unexpected point counts: %+v", trend.Metrics)
	}
	if trend.Metrics.Peak == nil || *trend.Metrics.Peak != 12500 {
		t.Fatalf("expected peak 12500, got %v", trend.Metrics.Peak)
	}
	if trend.Metrics.LargestIncrease == nil || *trend.Metrics.LargestIncrease != 2600 {
		t.Fatalf("expected largest single increase 2600, got %v", trend.Metrics.LargestIncrease)
	}
	if len(trend.Steps) != 8 {
		t.Fatalf("expected 8 ordered steps, got %d", len(trend.Steps))
	}
	if trend.Steps[0].Delta != nil {
		t.Fatalf("first point delta must stay unknown, got %d", *trend.Steps[0].Delta)
	}
	if trend.Steps[1].Delta == nil || *trend.Steps[1].Delta != 2600 {
		t.Fatalf("expected second point delta 2600, got %v", trend.Steps[1].Delta)
	}
	if len(trend.Compactions) != 1 {
		t.Fatalf("expected 1 compaction position, got %d", len(trend.Compactions))
	}
	c := trend.Compactions[0]
	if c.Before == nil || *c.Before != 12500 || c.After == nil || *c.After != 3400 || c.Delta == nil || *c.Delta != -9100 {
		t.Fatalf("expected compaction observation 12500 -> 3400 (-9100), got before=%v after=%v delta=%v", c.Before, c.After, c.Delta)
	}
	if !trend.Steps[5].Compacted || trend.Steps[5].Delta != nil || trend.Steps[5].Input != nil {
		t.Fatalf("compaction marker must not carry input or delta: %+v", trend.Steps[5])
	}
	if trend.Steps[6].Delta == nil || *trend.Steps[6].Delta != -9100 {
		t.Fatalf("expected point after compaction to compare with observed input before it, got %v", trend.Steps[6].Delta)
	}
	if len(snap.Context) != len(trend.Steps) {
		t.Fatalf("trend steps must keep observation order and length")
	}
	for i, step := range trend.Steps {
		if step.SessionKey == "" || step.SessionKey != snap.Context[i].SessionKey || step.Turn != snap.Context[i].Turn || step.At != snap.Context[i].At {
			t.Fatalf("step %d location differs from observation: %+v vs %+v", i, step, snap.Context[i])
		}
	}
}

func TestContextTrendLocationsForGrowthPeakAndCompaction(t *testing.T) {
	s := &sessionReader{dir: "demo/codex"}
	snap, err := s.snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	trend := analyzeContextTrend(snap.Context)
	key := snap.Context[0].SessionKey

	// 6800 - 4200 = 2600 on turn 1 at 02:05 UTC.
	if trend.LargestIncreaseAt == nil {
		t.Fatal("largest increase location missing")
	}
	loc := trend.LargestIncreaseAt
	if loc.SessionKey != key || loc.Turn != 1 || loc.At != 1770689100000 || *trend.Steps[1].Delta != 2600 {
		t.Fatalf("unexpected largest increase location: %+v", loc)
	}
	if trend.PeakAt == nil || trend.PeakAt.SessionKey != key || trend.PeakAt.Turn != 2 || trend.PeakAt.At != 1770689520000 {
		t.Fatalf("unexpected peak location: %+v", trend.PeakAt)
	}
	c := trend.Compactions[0]
	if c.SessionKey != key || c.Turn != 2 || c.At != 1770689580000 {
		t.Fatalf("unexpected compaction location: %+v", c)
	}
	if trend.PeakAt.Index != 4 || trend.Steps[4].Index != trend.PeakAt.Index {
		t.Fatalf("unexpected peak index: %+v", trend.PeakAt)
	}
	raw := mustJSON(t, trend)
	for _, want := range []string{
		`"largestIncrease":2600`,
		`"largestIncreaseAt":{"sessionKey":"` + key + `","turn":1,"at":1770689100000,"index":1}`,
		`"peak":12500`,
		`"compactions":[{"sessionKey":"` + key + `","turn":2,"at":1770689580000,"index":5,"before":12500,"after":3400,"delta":-9100}]`,
	} {
		if !strings.Contains(raw, want) {
			t.Fatalf("trend JSON missing %s: %s", want, raw)
		}
	}
	if !strings.Contains(raw, `"steps":[{"sessionKey":"`+key+`","turn":1,"at":1770688920000,"index":0,"input":4200,"delta":null}`) {
		t.Fatalf("first step must serialize unknown delta as null: %s", raw)
	}
}

func TestContextTrendSameTimestampLocationsStayDistinct(t *testing.T) {
	at := int64(1767225600000) // 2026-01-01T00:00:00.000Z
	input := func(v int64) *int64 { return &v }
	keys := sessionKeys{ProjectID: "project-a", SessionKey: "session-a"}
	points := []sessionObservation{
		{keys, observation{Session: "same-ms", Project: "p", At: at, Turn: 1, Source: sourceTokenUsageRecord, Input: input(100)}},
		{keys, observation{Session: "same-ms", Project: "p", At: at, Turn: 1, Source: sourceTokenUsageRecord, Input: input(160)}},
		{keys, observation{Session: "same-ms", Project: "p", At: at, Turn: 1, Source: sourceCompaction, Compacted: true}},
	}
	trend := analyzeContextTrend(points)
	if trend.Metrics.LargestIncrease == nil || *trend.Metrics.LargestIncrease != 60 {
		t.Fatalf("expected largest increase 60, got %v", trend.Metrics.LargestIncrease)
	}
	if trend.LargestIncreaseAt == nil || trend.LargestIncreaseAt.Index != 1 {
		t.Fatalf("largest increase must point at observation 1: %+v", trend.LargestIncreaseAt)
	}
	if len(trend.Compactions) != 1 || trend.Compactions[0].Index != 2 {
		t.Fatalf("compaction must point at observation 2: %+v", trend.Compactions)
	}
	for i, step := range trend.Steps {
		if step.Index != i {
			t.Fatalf("step %d has index %d", i, step.Index)
		}
	}
	if trend.LargestIncreaseAt.Index == trend.Steps[0].Index ||
		trend.Compactions[0].Index == trend.LargestIncreaseAt.Index ||
		trend.Compactions[0].Index == trend.Steps[0].Index {
		t.Fatalf("same-timestamp locations must be distinguishable: growth=%+v compaction=%+v", trend.LargestIncreaseAt, trend.Compactions[0])
	}
	raw := mustJSON(t, trend)
	if !strings.Contains(raw, `"largestIncreaseAt":{"sessionKey":"session-a","turn":1,"at":1767225600000,"index":1}`) {
		t.Fatalf("growth location JSON must carry index 1: %s", raw)
	}
	if !strings.Contains(raw, `"compactions":[{"sessionKey":"session-a","turn":1,"at":1767225600000,"index":2,"before":160,"after":null,"delta":null}]`) {
		t.Fatalf("compaction location JSON must carry index 2: %s", raw)
	}
}

func TestContextTrendEmptyKeepsUnknown(t *testing.T) {
	trend := analyzeContextTrend(nil)
	if trend.Metrics.Peak != nil || trend.Metrics.LargestIncrease != nil || trend.PeakAt != nil || trend.LargestIncreaseAt != nil {
		t.Fatalf("empty trend must keep metrics unknown: %+v", trend)
	}
	if trend.Metrics.ValidPoints != 0 || trend.Metrics.Compactions != 0 || len(trend.Steps) != 0 || len(trend.Compactions) != 0 {
		t.Fatalf("unexpected empty trend: %+v", trend)
	}
	raw, err := json.Marshal(trend)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"peak":null`) || !strings.Contains(string(raw), `"largestIncrease":null`) {
		t.Fatalf("unknown metrics must be null: %s", raw)
	}
}
