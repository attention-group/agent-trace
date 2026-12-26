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
	if stats.OutputBytes == nil || *stats.OutputBytes != 26 {
		t.Fatalf("expected 26 output bytes, got %v", stats.OutputBytes)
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
	if stats.OutputBytes == nil || *stats.OutputBytes != 3+7 {
		t.Fatalf("unexpected output bytes: %v", stats.OutputBytes)
	}
	// Explicit output bytes take precedence over the raw size.
	if *stats.OutputBytes == 3+99+7 {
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

func TestExampleLoginStatsJSONContract(t *testing.T) {
	snap, points := demoPoints(t)
	// Field names and nullability are the contract shared with web/src/stats.ts:
	// cost has no pricing source yet, so it stays null rather than 0.
	want := `{"calls":{"total":4,"success":3,"failed":1,"unknown":0,"pending":0},` +
		`"duration":{"samples":2,"meanMs":60000},` +
		`"input":{"peak":12500,"latest":3900,"compactions":1,"validPoints":7},` +
		`"outputBytes":26,"cost":null}`
	if got := mustJSON(t, summarizeSession(snap.Calls, points)); got != want {
		t.Fatalf("stats JSON contract changed\n got: %s\nwant: %s", got, want)
	}
}

func TestSessionStatsPageMergeEdgeCases(t *testing.T) {
	t.Run("later page without valid input keeps first peak and latest", func(t *testing.T) {
		first := summarizeSession(nil, []observation{{Input: int64ptr(800)}, {Input: int64ptr(12500)}})
		second := summarizeSession(nil, []observation{{Compacted: true}, {}, {Input: int64ptr(-1)}})
		merged := mergeSessionStats(first, second)
		if merged.Input.Peak == nil || *merged.Input.Peak != 12500 ||
			merged.Input.Latest == nil || *merged.Input.Latest != 12500 ||
			merged.Input.Compactions != 1 || merged.Input.ValidPoints != 2 {
			t.Fatalf("unexpected merged input: %+v", merged.Input)
		}
	})

	t.Run("measured zero on later page overrides first latest and peak of zero survives", func(t *testing.T) {
		first := summarizeSession(nil, []observation{{Compacted: true}, {Input: int64ptr(-1)}})
		second := summarizeSession(nil, []observation{{Input: int64ptr(0)}})
		merged := mergeSessionStats(first, second)
		if merged.Input.Peak == nil || *merged.Input.Peak != 0 ||
			merged.Input.Latest == nil || *merged.Input.Latest != 0 ||
			merged.Input.Compactions != 1 || merged.Input.ValidPoints != 1 {
			t.Fatalf("unexpected merged input: %+v", merged.Input)
		}
		if !strings.Contains(mustJSON(t, merged), `"peak":0,"latest":0`) {
			t.Fatalf("measured zero must not serialize as null: %s", mustJSON(t, merged))
		}
	})

	t.Run("zero duration on one page survives missing and pending pages", func(t *testing.T) {
		pages := [][]Call{
			{{OK: intptr(1), Duration: int64ptr(0)}},
			{{OK: intptr(1)}, {OK: intptr(0), Pending: true, Duration: int64ptr(900)}},
			{{OK: intptr(1), Duration: int64ptr(-1)}},
		}
		merged := summarizeSession(pages[0], nil)
		for _, page := range pages[1:] {
			merged = mergeSessionStats(merged, summarizeSession(page, nil))
		}
		if merged.Calls != (callCounts{Total: 4, Success: 3, Pending: 1}) {
			t.Fatalf("unexpected call counts: %+v", merged.Calls)
		}
		if merged.Duration.Samples != 1 || merged.Duration.MeanMs == nil || *merged.Duration.MeanMs != 0 {
			t.Fatalf("expected only the measured zero sample, got %+v", merged.Duration)
		}
	})

	t.Run("pages with no duration samples stay unknown", func(t *testing.T) {
		first := summarizeSession([]Call{{OK: intptr(1)}, {Pending: true, Duration: int64ptr(50)}}, nil)
		second := summarizeSession([]Call{{OK: intptr(1), Duration: int64ptr(-1)}}, nil)
		merged := mergeSessionStats(first, second)
		if merged.Duration.Samples != 0 || merged.Duration.MeanMs != nil {
			t.Fatalf("no measured sample may produce a mean: %+v", merged.Duration)
		}
		if !strings.Contains(mustJSON(t, merged), `"duration":{"samples":0,"meanMs":null}`) {
			t.Fatalf("unknown mean must stay null: %s", mustJSON(t, merged))
		}
	})

	t.Run("empty page merge is neutral", func(t *testing.T) {
		snap, points := demoPoints(t)
		whole := summarizeSession(snap.Calls, points)
		merged := mergeSessionStats(summarizeSession(nil, nil), whole)
		merged = mergeSessionStats(merged, summarizeSession(nil, nil))
		if !reflect.DeepEqual(merged, whole) {
			t.Fatalf("empty pages changed stats\n got: %+v\nwant: %+v", merged, whole)
		}
	})
}

func TestSessionStatsOutputBytesMissingZeroAndContextRaw(t *testing.T) {
	t.Run("calls without recorded output stay null", func(t *testing.T) {
		for _, calls := range [][]Call{
			nil,
			{{Pending: true}},
			{{OK: intptr(1)}, {OK: intptr(0), Raw: 0, Returned: 0}},
		} {
			stats := summarizeSession(calls, nil)
			if stats.OutputBytes != nil {
				t.Fatalf("missing output must stay unknown: %v", *stats.OutputBytes)
			}
			if payload := mustJSON(t, stats); !strings.Contains(payload, `"outputBytes":null`) {
				t.Fatalf("missing output must serialize as null: %s", payload)
			}
		}
	})

	t.Run("null output event is missing and empty text is measured zero", func(t *testing.T) {
		var missing, empty Call
		missing.completeOutput([]byte(`null`))
		empty.completeOutput([]byte(`""`))
		if missing.Output != nil || empty.Output == nil || *empty.Output != 0 {
			t.Fatalf("unexpected parsed outputs: %v %v", missing.Output, empty.Output)
		}
		if got := summarizeSession([]Call{missing}, nil); got.OutputBytes != nil {
			t.Fatalf("null output must stay unknown: %d", *got.OutputBytes)
		}
		got := summarizeSession([]Call{empty}, nil)
		if got.OutputBytes == nil || *got.OutputBytes != 0 {
			t.Fatalf("empty text must be measured zero: %v", got.OutputBytes)
		}
		if payload := mustJSON(t, got); !strings.Contains(payload, `"outputBytes":0`) {
			t.Fatalf("measured zero must serialize as 0: %s", payload)
		}
	})

	t.Run("context mode raw bytes remain valid samples", func(t *testing.T) {
		stats := summarizeSession([]Call{{Raw: 221, Returned: 221}, {Raw: 0, Returned: 2419}}, nil)
		if stats.OutputBytes == nil || *stats.OutputBytes != 221 {
			t.Fatalf("context mode raw bytes must be summed: %v", stats.OutputBytes)
		}
		zero := summarizeSession([]Call{{Raw: 0, Returned: 2419}}, nil)
		if zero.OutputBytes == nil || *zero.OutputBytes != 0 {
			t.Fatalf("context mode measured zero raw must stay 0: %v", zero.OutputBytes)
		}
	})

	t.Run("missing and measured pages merge in either order", func(t *testing.T) {
		missing := summarizeSession([]Call{{Pending: true}}, nil)
		measured := summarizeSession([]Call{{Output: int64ptr(0)}, {Output: int64ptr(26)}}, nil)
		for _, merged := range []sessionStats{
			mergeSessionStats(missing, measured),
			mergeSessionStats(measured, missing),
		} {
			if merged.OutputBytes == nil || *merged.OutputBytes != 26 {
				t.Fatalf("merged output bytes must keep measured total: %v", merged.OutputBytes)
			}
		}
		allMissing := mergeSessionStats(missing, summarizeSession([]Call{{OK: intptr(1)}}, nil))
		if allMissing.OutputBytes != nil {
			t.Fatalf("missing pages must stay unknown: %v", *allMissing.OutputBytes)
		}
		if payload := mustJSON(t, allMissing); !strings.Contains(payload, `"outputBytes":null`) {
			t.Fatalf("merged missing output must serialize as null: %s", payload)
		}
	})
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
