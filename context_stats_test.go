package main

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func demoPoints(t *testing.T) (sessionSnapshot, []observation) {
	t.Helper()
	s := &sessionReader{dir: "demo/codex"}
	snap, err := s.snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	points := make([]observation, 0, len(snap.Context))
	for _, p := range snap.Context {
		points = append(points, p.observation)
	}
	return snap, points
}

func TestExampleLoginSessionStats(t *testing.T) {
	snap, points := demoPoints(t)
	stats := summarizeSession(snap.Calls, points)

	if stats.Calls != (callCounts{Total: 4, Success: 3, Failed: 1}) {
		t.Fatalf("unexpected call counts: %+v", stats.Calls)
	}
	if stats.Duration.Samples != 2 || stats.Duration.MeanMs == nil || *stats.Duration.MeanMs != 60000 {
		t.Fatalf("expected two duration samples averaging 60000 ms, got %d %v", stats.Duration.Samples, stats.Duration.MeanMs)
	}
	if stats.Input.ValidPoints != 7 || stats.Input.Compactions != 1 || stats.Input.Peak == nil || *stats.Input.Peak != 12500 || stats.Input.Latest == nil || *stats.Input.Latest != 3900 {
		t.Fatalf("unexpected input summary: %+v", stats.Input)
	}
	if stats.OutputBytes != 26 {
		t.Fatalf("expected 26 output bytes, got %d", stats.OutputBytes)
	}
	if stats.Cost != nil {
		t.Fatalf("cost must stay unknown, got %v", *stats.Cost)
	}
}

func TestSessionStatsPagesMatchWholeSession(t *testing.T) {
	snap, points := demoPoints(t)
	whole := summarizeSession(snap.Calls, points)

	// Split the fixed sample into two call pages and two usage pages, then
	// merge the page summaries in order.
	for callSplit := 1; callSplit < len(snap.Calls); callSplit++ {
		firstCalls := summarizeSession(snap.Calls[:callSplit], points[:4])
		secondCalls := summarizeSession(snap.Calls[callSplit:], points[4:])
		merged := mergeSessionStats(firstCalls, secondCalls)
		if !reflect.DeepEqual(merged, whole) {
			t.Fatalf("call split %d: merged stats differ\n got: %+v\nwant: %+v", callSplit, merged, whole)
		}
	}
	for pointSplit := 1; pointSplit < len(points); pointSplit++ {
		first := summarizeSession(snap.Calls[:2], points[:pointSplit])
		second := summarizeSession(snap.Calls[2:], points[pointSplit:])
		merged := mergeSessionStats(first, second)
		if !reflect.DeepEqual(merged, whole) {
			t.Fatalf("point split %d: merged stats differ\n got: %+v\nwant: %+v", pointSplit, merged, whole)
		}
	}
}

func int64ptr(v int64) *int64 { return &v }
func intptr(v int) *int       { return &v }

func TestSessionStatsDurationExcludesPendingAndMissing(t *testing.T) {
	calls := []Call{
		{OK: intptr(1), Duration: int64ptr(0)},                   // measured zero counts
		{OK: intptr(0), Duration: nil},                           // missing duration is excluded
		{OK: intptr(1), Duration: int64ptr(1000), Pending: true}, // unfinished call is excluded
		{OK: nil, Duration: int64ptr(250)},                       // unknown status but measured
		{OK: intptr(1), Duration: int64ptr(-5)},                  // negative duration is not a sample
		{OK: intptr(1), Duration: int64ptr(500), Output: int64ptr(3), Raw: 99},
		{OK: nil, Raw: 7}, // output falls back to raw bytes
	}
	stats := summarizeSession(calls, nil)
	want := callCounts{Total: 7, Success: 3, Failed: 1, Unknown: 2, Pending: 1}
	if stats.Calls != want {
		t.Fatalf("unexpected counts: %+v", stats.Calls)
	}
	if stats.Duration.Samples != 3 || stats.Duration.MeanMs == nil || *stats.Duration.MeanMs != 250 {
		t.Fatalf("expected 3 samples (0, 250, 500 ms) averaging 250 ms, got %d %v", stats.Duration.Samples, stats.Duration.MeanMs)
	}
	if stats.OutputBytes != 3+7 {
		t.Fatalf("unexpected output bytes: %d", stats.OutputBytes)
	}
	// Explicit output bytes take precedence over the raw size.
	if stats.OutputBytes == 3+99+7 {
		t.Fatal("raw bytes must not be added on top of recorded output bytes")
	}
}

func TestSessionStatsZeroDurationAndMissingDurationMean(t *testing.T) {
	zero := summarizeSession([]Call{{OK: intptr(1), Duration: int64ptr(0)}}, nil)
	if zero.Duration.Samples != 1 || zero.Duration.MeanMs == nil || *zero.Duration.MeanMs != 0 {
		t.Fatalf("zero duration must be a sample: %+v", zero.Duration)
	}
	missing := summarizeSession([]Call{{OK: intptr(1)}, {OK: intptr(0), Pending: true, Duration: int64ptr(10)}}, nil)
	if missing.Duration.Samples != 0 || missing.Duration.MeanMs != nil {
		t.Fatalf("missing or pending durations must not form a mean: %+v", missing.Duration)
	}
	if !strings.Contains(mustJSON(t, missing), `"meanMs":null`) {
		t.Fatalf("unknown mean must be null: %s", mustJSON(t, missing))
	}
}

func TestSessionStatsInputMissingZeroAndCompaction(t *testing.T) {
	points := []observation{
		{Input: nil},
		{Input: int64ptr(-1)},
		{Compacted: true, Input: int64ptr(9000)},
		{Input: int64ptr(0)},
		{Input: int64ptr(120)},
	}
	stats := summarizeSession(nil, points)
	if stats.Input.ValidPoints != 2 || stats.Input.Compactions != 1 {
		t.Fatalf("unexpected input counts: %+v", stats.Input)
	}
	if stats.Input.Peak == nil || *stats.Input.Peak != 120 || stats.Input.Latest == nil || *stats.Input.Latest != 120 {
		t.Fatalf("unexpected peak/latest: %+v", stats.Input)
	}

	onlyZero := summarizeSession(nil, []observation{{Input: int64ptr(0)}})
	if onlyZero.Input.Peak == nil || *onlyZero.Input.Peak != 0 || onlyZero.Input.Latest == nil || *onlyZero.Input.Latest != 0 {
		t.Fatalf("zero input must stay measured: %+v", onlyZero.Input)
	}

	missing := summarizeSession(nil, []observation{{}, {Compacted: true}})
	if missing.Input.Peak != nil || missing.Input.Latest != nil {
		t.Fatalf("missing input must stay unknown: %+v", missing.Input)
	}
	payload := mustJSON(t, missing)
	if !strings.Contains(payload, `"peak":null,"latest":null`) || !strings.Contains(payload, `"cost":null`) {
		t.Fatalf("unknown values must serialize as null: %s", payload)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
