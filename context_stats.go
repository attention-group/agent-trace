package main

// Session-wide aggregates for the whole-session stats card. Rates that have no
// measured samples stay nil so the JSON null is shown as "未知" instead of 0.

// callCounts covers the four call states. Pending wins over ok, matching
// status() in web/src/trace.ts.
type callCounts struct {
	Total   int `json:"total"`
	Success int `json:"success"`
	Failed  int `json:"failed"`
	Unknown int `json:"unknown"`
	Pending int `json:"pending"`
}

// durationSummary only averages completed calls with a recorded duration.
// A measured zero is a valid sample; missing and pending calls are excluded.
type durationSummary struct {
	Samples int      `json:"samples"`
	MeanMs  *float64 `json:"meanMs"`
	totalMs int64
}

// inputSummary only counts valid input points. Missing input and compaction
// markers are not samples; a measured zero input is counted.
type inputSummary struct {
	Peak        *int64 `json:"peak"`
	Latest      *int64 `json:"latest"`
	Compactions int    `json:"compactions"`
	ValidPoints int    `json:"validPoints"`
}

type sessionStats struct {
	Calls    callCounts      `json:"calls"`
	Duration durationSummary `json:"duration"`
	Input    inputSummary    `json:"input"`
	// OutputBytes stays nil when no call recorded an output size; a measured
	// zero stays 0.
	OutputBytes *int64 `json:"outputBytes"`
	// Cost stays nil: the local log has no pricing fields, so the card shows
	// unknown instead of treating tokens as money.
	Cost *float64 `json:"cost"`
}

// callBytes returns a call's recorded output size, or nil when none exists.
// Codex calls only carry Output (set from the logged text); Context Mode rows
// carry Raw and Returned from the journal. A zero Raw alone can be a Codex
// default, so only count Raw when the row also has a recorded size.
func callBytes(c Call) *int64 {
	if c.Output != nil {
		v := *c.Output
		return &v
	}
	if c.Raw > 0 || c.Returned > 0 {
		v := c.Raw
		return &v
	}
	return nil
}

func addBytes(a, b *int64) *int64 {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	v := *a + *b
	return &v
}

// summarizeSession aggregates calls and usage observations from the start of a
// session. Input is a slice so callers can pass pages or the whole session.
func summarizeSession(calls []Call, points []observation) sessionStats {
	var s sessionStats
	for _, c := range calls {
		s.Calls.Total++
		switch {
		case c.Pending:
			s.Calls.Pending++
		case c.OK != nil && *c.OK == 1:
			s.Calls.Success++
		case c.OK != nil && *c.OK == 0:
			s.Calls.Failed++
		default:
			s.Calls.Unknown++
		}
		s.OutputBytes = addBytes(s.OutputBytes, callBytes(c))
		if !c.Pending && c.Duration != nil && *c.Duration >= 0 {
			s.Duration.Samples++
			s.Duration.totalMs += *c.Duration
		}
	}
	if s.Duration.Samples > 0 {
		mean := float64(s.Duration.totalMs) / float64(s.Duration.Samples)
		s.Duration.MeanMs = &mean
	}
	for _, p := range points {
		if p.Compacted {
			s.Input.Compactions++
			continue
		}
		if p.Input == nil || *p.Input < 0 {
			continue
		}
		value := *p.Input
		s.Input.ValidPoints++
		if s.Input.Peak == nil || value > *s.Input.Peak {
			s.Input.Peak = &value
		}
		s.Input.Latest = &value
	}
	return s
}

// mergeSessionStats combines stats from consecutive slices (for example two
// call pages) into the same result as summarizing the concatenated slices.
// Later slices carry the most recent valid input.
func mergeSessionStats(first, second sessionStats) sessionStats {
	out := sessionStats{
		Calls: callCounts{
			Total:   first.Calls.Total + second.Calls.Total,
			Success: first.Calls.Success + second.Calls.Success,
			Failed:  first.Calls.Failed + second.Calls.Failed,
			Unknown: first.Calls.Unknown + second.Calls.Unknown,
			Pending: first.Calls.Pending + second.Calls.Pending,
		},
		OutputBytes: addBytes(first.OutputBytes, second.OutputBytes),
		Input: inputSummary{
			Peak:        maxInput(first.Input.Peak, second.Input.Peak),
			Latest:      second.Input.Latest,
			Compactions: first.Input.Compactions + second.Input.Compactions,
			ValidPoints: first.Input.ValidPoints + second.Input.ValidPoints,
		},
	}
	if out.Input.Latest == nil {
		out.Input.Latest = first.Input.Latest
	}
	out.Duration.Samples = first.Duration.Samples + second.Duration.Samples
	out.Duration.totalMs = first.Duration.totalMs + second.Duration.totalMs
	if out.Duration.Samples > 0 {
		mean := float64(out.Duration.totalMs) / float64(out.Duration.Samples)
		out.Duration.MeanMs = &mean
	}
	return out
}

func maxInput(a, b *int64) *int64 {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	if *b > *a {
		return b
	}
	return a
}
