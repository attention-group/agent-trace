package main

import (
	"encoding/json"
	"strings"
	"time"
)

// Minimal origin labels for one usage observation. A collapsed mirror report
// joins both labels with "+", for example "token_count+token_usage_record".
const (
	sourceTokenCount       = "token_count"
	sourceTokenUsageRecord = "token_usage_record"
	sourceCompaction       = "compaction"
)

type usage struct {
	Input  *int64 `json:"input_tokens"`
	Cached *int64 `json:"cached_input_tokens"`
	Output *int64 `json:"output_tokens"`
	Total  int64  `json:"total_tokens"`
}

type usageInfo struct {
	Last   usage `json:"last_token_usage"`
	Total  usage `json:"total_token_usage"`
	Window int64 `json:"model_context_window"`
}

type observation struct {
	Session   string `json:"session"`
	Project   string `json:"project"`
	At        int64  `json:"at"`
	Turn      int    `json:"turn"`
	Source    string `json:"source,omitempty"`
	Input     *int64 `json:"input,omitempty"`
	Cached    *int64 `json:"cached,omitempty"`
	Output    *int64 `json:"output,omitempty"`
	Window    int64  `json:"window,omitempty"`
	Compacted bool   `json:"compacted,omitempty"`
}

type contextHistory struct {
	points     []observation
	window     int64
	lastTotal  int64
	lastSource string
	responses  map[string]bool
}

// Input is a per-request observation. Cumulative usage cannot describe a
// context window and is only used to recognize repeated token_count reports.
func (r *rollout) observe(e event) {
	p := e.Payload
	if r.session == "" {
		return
	}
	h := &r.history
	if p.Window > 0 {
		h.window = p.Window
	}
	at, err := time.Parse(time.RFC3339Nano, e.Timestamp)
	if err != nil {
		return
	}
	point := observation{Session: r.session, Project: r.project, At: at.UnixMilli(), Turn: r.turn}
	var u usage
	// source is the stream that reported this observation; reports without a
	// per-request input never become points, so they carry no label.
	var source string
	switch {
	case e.Type == "compacted" || (e.Type == "event_msg" && (p.Type == "context_compacted" || (p.Type == "item_completed" && p.Item.Type == "ContextCompaction"))) || (e.Type == "response_item" && p.Type == "compaction"):
		point.Compacted = true
		source = sourceCompaction
		if n := len(h.points); n > 0 && h.points[n-1].Compacted && h.points[n-1].Turn == r.turn {
			return
		}
	case e.Type == "event_msg" && p.Type == "token_count":
		source = sourceTokenCount
		var info usageInfo
		if json.Unmarshal(p.Info, &info) != nil {
			return
		}
		// The window is session configuration, not a sample: keep positive
		// updates even when this report carries no usable input.
		if info.Window > 0 {
			h.window = info.Window
		}
		if info.Last.Input == nil || *info.Last.Input < 0 {
			return
		}
		if info.Total.Total > 0 && h.lastTotal == info.Total.Total {
			return
		}
		h.lastTotal = info.Total.Total
		u = info.Last
	case e.Type == "token_usage_record":
		source = sourceTokenUsageRecord
		if json.Unmarshal(p.Usage, &u) != nil || u.Input == nil || *u.Input < 0 {
			return
		}
		if p.Response != "" {
			if h.responses == nil {
				h.responses = map[string]bool{}
			}
			if h.responses[p.Response] {
				return
			}
			h.responses[p.Response] = true
		}
	default:
		return
	}
	if !point.Compacted {
		point.Input, point.Cached, point.Output, point.Window = u.Input, u.Cached, u.Output, h.window
		// Some versions emit both forms for one request. Collapse only adjacent
		// matching reports from different streams, retaining the richer fields.
		if n := len(h.points); n > 0 && h.lastSource != "" && h.lastSource != source {
			prev := &h.points[n-1]
			if prev.Project == point.Project && prev.Turn == r.turn && prev.Input != nil && *prev.Input == *point.Input &&
				point.At >= prev.At && point.At-prev.At <= 2000 &&
				(prev.Output == nil || point.Output == nil || *prev.Output == *point.Output) {
				if point.Window > 0 {
					prev.Window = point.Window
				}
				if point.Cached != nil {
					prev.Cached = point.Cached
				}
				if point.Output != nil {
					prev.Output = point.Output
				}
				prev.Source = joinSources(prev.Source, source)
				h.lastSource = ""
				return
			}
		}
	}
	h.lastSource = source
	point.Source = source
	h.points = append(h.points, point)
}

// joinSources keeps each stream label once when a mirror report is collapsed
// onto the observation it repeats.
func joinSources(existing, added string) string {
	if existing == "" {
		return added
	}
	for _, s := range strings.Split(existing, "+") {
		if s == added {
			return existing
		}
	}
	return existing + "+" + added
}
