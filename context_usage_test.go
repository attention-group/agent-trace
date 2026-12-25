package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDemoUsageSourcesAndSampleCount(t *testing.T) {
	s := &sessionReader{dir: "demo/codex"}
	snap, err := s.snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Calls) != 4 {
		t.Fatalf("expected 4 calls, got %d", len(snap.Calls))
	}
	valid, compactions := 0, 0
	for _, p := range snap.Context {
		if p.Compacted {
			compactions++
		} else if p.Input != nil {
			valid++
		}
	}
	if valid != 7 || compactions != 1 {
		t.Fatalf("expected 7 valid points and 1 compaction, got %d and %d", valid, compactions)
	}
	for _, p := range snap.Context {
		if p.Source == "" {
			t.Fatalf("missing source on %+v", p)
		}
		if !p.Compacted && p.Source != sourceTokenCount {
			t.Fatalf("unexpected demo source %q", p.Source)
		}
	}
}

func TestUsageSourcesMirrorMissingAndZero(t *testing.T) {
	dir := t.TempDir()
	lines := []string{
		`{"timestamp":"2025-01-02T00:00:00Z","type":"session_meta","payload":{"id":"synthetic","cwd":"/tmp/demo"}}`,
		`{"timestamp":"2025-01-02T00:00:01Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":120,"cached_input_tokens":90,"output_tokens":10},"total_token_usage":{"total_tokens":130},"model_context_window":1000}}}`,
		`{"timestamp":"2025-01-02T00:00:02Z","type":"token_usage_record","payload":{"response_id":"r1","usage":{"input_tokens":120,"output_tokens":10}}}`,
		`{"timestamp":"2025-01-02T00:00:03Z","type":"token_usage_record","payload":{"response_id":"r1","usage":{"input_tokens":120,"output_tokens":10}}}`,
		`{"timestamp":"2025-01-02T00:00:04Z","type":"token_usage_record","payload":{"response_id":"r-missing","usage":{"output_tokens":5}}}`,
		`{"timestamp":"2025-01-02T00:00:05Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":99999}}}}`,
		`{"timestamp":"2025-01-02T00:00:06Z","type":"token_usage_record","payload":{"response_id":"r-zero","usage":{"input_tokens":0}}}`,
		`{"timestamp":"2025-01-02T00:00:07Z","type":"compacted","payload":{}}`,
		`{"timestamp":"2025-01-02T00:00:08Z","type":"event_msg","payload":{"type":"context_compacted"}}`,
	}
	if err := os.WriteFile(filepath.Join(dir, "sample.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	s := &sessionReader{dir: dir}
	snap, err := s.snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	valid, compactions := 0, 0
	for _, p := range snap.Context {
		if p.Compacted {
			compactions++
		} else if p.Input != nil {
			valid++
		}
	}
	if valid != 2 || compactions != 1 {
		t.Fatalf("expected 2 valid points and 1 compaction, got %d and %d: %+v", valid, compactions, snap.Context)
	}
	p := snap.Context
	if len(p) != 3 {
		t.Fatalf("expected 2 samples plus 1 marker, got %d", len(p))
	}
	if *p[0].Input != 120 || p[0].Source != "token_count+token_usage_record" || p[0].Cached == nil || *p[0].Cached != 90 || p[0].Window != 1000 {
		t.Fatalf("mirror report not collapsed with both sources: %+v", p[0])
	}
	if *p[1].Input != 0 || p[1].Source != sourceTokenUsageRecord {
		t.Fatalf("zero input sample lost: %+v", p[1])
	}
	if !p[2].Compacted || p[2].Source != sourceCompaction {
		t.Fatalf("compaction marker missing: %+v", p[2])
	}
}

func TestNegativeInputDoesNotConsumeDedupState(t *testing.T) {
	t.Run("token_usage_record response id", func(t *testing.T) {
		r := rollout{session: "test", project: "demo"}
		var seq int64
		for _, entry := range []string{
			`"type":"token_usage_record","payload":{"response_id":"r1","usage":{"input_tokens":-1}}`,
			`"type":"token_usage_record","payload":{"response_id":"r1","usage":{"input_tokens":0}}`,
			`"type":"compacted","payload":{}`,
			`"type":"token_usage_record","payload":{"response_id":"r1","usage":{"input_tokens":0}}`,
		} {
			if !r.consume([]byte(`{"timestamp":"2025-01-01T00:00:00Z",`+entry+"}"), &seq) {
				t.Fatal("invalid test record")
			}
		}
		p := r.history.points
		if len(p) != 2 || p[0].Input == nil || *p[0].Input != 0 || !p[1].Compacted {
			t.Fatalf("expected one zero sample and one compaction, got %+v", p)
		}
	})

	t.Run("token_count total", func(t *testing.T) {
		r := rollout{session: "test", project: "demo"}
		var seq int64
		for _, entry := range []string{
			`"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":-1},"total_token_usage":{"total_tokens":130}}}`,
			`"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":0},"total_token_usage":{"total_tokens":130}}}`,
			`"type":"compacted","payload":{}`,
			`"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":0},"total_token_usage":{"total_tokens":130}}}`,
		} {
			if !r.consume([]byte(`{"timestamp":"2025-01-01T00:00:00Z",`+entry+"}"), &seq) {
				t.Fatal("invalid test record")
			}
		}
		p := r.history.points
		if len(p) != 2 || p[0].Input == nil || *p[0].Input != 0 || !p[1].Compacted {
			t.Fatalf("expected one zero sample and one compaction, got %+v", p)
		}
	})
}

func TestMissingInputStillUpdatesWindow(t *testing.T) {
	r := rollout{session: "test", project: "demo"}
	var seq int64
	for _, entry := range []string{
		`"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":100},"model_context_window":1000}}`,
		`"type":"event_msg","payload":{"type":"token_count","info":{"model_context_window":2000}}`,
		`"type":"token_usage_record","payload":{"response_id":"r2","usage":{"input_tokens":500}}`,
	} {
		if !r.consume([]byte(`{"timestamp":"2025-01-01T00:00:00Z",`+entry+"}"), &seq) {
			t.Fatal("invalid test record")
		}
	}
	p := r.history.points
	if len(p) != 2 {
		t.Fatalf("expected 2 valid points, got %d: %+v", len(p), p)
	}
	if p[0].Input == nil || *p[0].Input != 100 || p[0].Window != 1000 {
		t.Fatalf("unexpected first point: %+v", p[0])
	}
	if p[1].Input == nil || *p[1].Input != 500 || p[1].Window != 2000 {
		t.Fatalf("window update from input-less report lost: %+v", p[1])
	}
}
