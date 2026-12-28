package main

// Context trend analysis over ordered observations. Metrics and locations are
// returned separately: a caller reads the numbers from Metrics and points the
// UI at a step with the session key, turn and timestamp in the location. A
// value that has no supporting observation stays nil and is rendered as
// unknown instead of zero.

// trendLocation identifies one observation in recorded order. Index is the
// zero-based position in that order and keeps observations distinguishable when
// they share the same session key, turn and timestamp.
type trendLocation struct {
	SessionKey string `json:"sessionKey,omitempty"`
	Turn       int    `json:"turn"`
	At         int64  `json:"at"`
	Index      int    `json:"index"`
}

type trendStep struct {
	trendLocation
	Input *int64 `json:"input"`
	// Delta is the difference from the previous valid input observation. The
	// first valid point and points with missing input keep a nil delta.
	Delta     *int64 `json:"delta"`
	Compacted bool   `json:"compacted,omitempty"`
}

// compactionTrend records the observed input before a compaction marker and
// the next valid input after it. The difference is an observation gap, not a
// billing or savings figure.
type compactionTrend struct {
	trendLocation
	Before *int64 `json:"before"`
	After  *int64 `json:"after"`
	Delta  *int64 `json:"delta"`
}

type trendMetrics struct {
	Peak            *int64 `json:"peak"`
	LargestIncrease *int64 `json:"largestIncrease"`
	Compactions     int    `json:"compactions"`
	ValidPoints     int    `json:"validPoints"`
}

type contextTrend struct {
	Metrics           trendMetrics      `json:"metrics"`
	PeakAt            *trendLocation    `json:"peakAt"`
	LargestIncreaseAt *trendLocation    `json:"largestIncreaseAt"`
	Steps             []trendStep       `json:"steps"`
	Compactions       []compactionTrend `json:"compactions"`
}

// analyzeContextTrend walks observations in their recorded order. Missing
// inputs and compaction markers are kept as markers: they never become a
// sample and never move the previous observed input. Differences only combine
// two valid observed inputs, so a gap can make a delta unknown but never
// invents one.
func analyzeContextTrend(points []sessionObservation) contextTrend {
	out := contextTrend{
		Steps:       make([]trendStep, 0, len(points)),
		Compactions: []compactionTrend{},
	}
	var previous *int64
	// Indexes of compaction markers that still wait for a following valid
	// input. A second compaction before any valid input leaves the earlier
	// marker unresolved instead of attributing the next input to both.
	pending := []int{}
	for i, point := range points {
		loc := trendLocation{SessionKey: point.SessionKey, Turn: point.Turn, At: point.At, Index: i}
		step := trendStep{trendLocation: loc, Compacted: point.Compacted}
		if point.Compacted {
			out.Metrics.Compactions++
			pending = pending[:0]
			out.Compactions = append(out.Compactions, compactionTrend{
				trendLocation: loc,
				Before:        copyInt64(previous),
			})
			pending = append(pending, len(out.Compactions)-1)
			out.Steps = append(out.Steps, step)
			continue
		}
		if point.Input == nil || *point.Input < 0 {
			// Lacking evidence: keep the marker in sequence without delta.
			out.Steps = append(out.Steps, step)
			continue
		}
		value := *point.Input
		input := value
		step.Input = &input
		out.Metrics.ValidPoints++
		if previous != nil {
			delta := value - *previous
			step.Delta = &delta
			if delta > 0 && (out.Metrics.LargestIncrease == nil || delta > *out.Metrics.LargestIncrease) {
				largest := delta
				out.Metrics.LargestIncrease = &largest
				at := loc
				out.LargestIncreaseAt = &at
			}
		}
		if out.Metrics.Peak == nil || value > *out.Metrics.Peak {
			peak := value
			out.Metrics.Peak = &peak
			at := loc
			out.PeakAt = &at
		}
		for _, i := range pending {
			after := value
			out.Compactions[i].After = &after
			if before := out.Compactions[i].Before; before != nil {
				delta := value - *before
				out.Compactions[i].Delta = &delta
			}
		}
		pending = pending[:0]
		prev := value
		previous = &prev
		out.Steps = append(out.Steps, step)
	}
	return out
}

func copyInt64(v *int64) *int64 {
	if v == nil {
		return nil
	}
	c := *v
	return &c
}
