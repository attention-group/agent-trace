package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

// statsScope tells the caller how much of the session the figures cover. The
// aggregate is always computed from the whole session, never from a call page
// or a filtered view.
type statsScope struct {
	Calls  int `json:"calls"`
	Points int `json:"points"`
}

// sessionStatsResponse embeds the D02 stats shape at the top level so clients
// can pass the response straight to statsCells, and adds the D03 trend for the
// same single session. Trend, observations and sources are omitted when the
// caller asks for include=stats.
type sessionStatsResponse struct {
	sessionStats
	SessionKey   string               `json:"sessionKey,omitempty"`
	ProjectID    string               `json:"projectId,omitempty"`
	Scope        statsScope           `json:"scope"`
	Trend        *contextTrend        `json:"trend,omitempty"`
	Observations []sessionObservation `json:"observations,omitempty"`
	Sources      []string             `json:"sources,omitempty"`
}

func registerAnalysisRoutes(mux *http.ServeMux, read sessionQuery) {
	mux.HandleFunc("GET /api/sessions/{id}/stats", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		writeError := func(status int, message string) {
			w.WriteHeader(status)
			json.NewEncoder(w).Encode(map[string]string{"error": message})
		}
		id := r.PathValue("id")
		if id == "" {
			writeError(http.StatusNotFound, "session not found")
			return
		}
		// D04's read-only entry scopes every query by both projectId and
		// sessionKey; the path carries the sessionKey, projectId comes from query.
		projectID := r.URL.Query().Get("projectId")
		if projectID == "" {
			writeError(http.StatusBadRequest, "projectId is required")
			return
		}
		calls, points, err := read(r.Context(), projectID, id)
		if err != nil {
			writeStatsLookupError(w, err)
			return
		}
		stats := summarizeSession(calls, observationsOf(points))
		resp := sessionStatsResponse{
			sessionStats: stats,
			SessionKey:   id,
			ProjectID:    projectID,
			Scope:        statsScope{Calls: len(calls), Points: len(points)},
		}
		if r.URL.Query().Get("include") != "stats" {
			trend := analyzeContextTrend(points)
			resp.Trend = &trend
			resp.Observations = points
			resp.Sources = observationSources(points)
		}
		json.NewEncoder(w).Encode(resp)
	})
}

func writeStatsLookupError(w http.ResponseWriter, err error) {
	w.Header().Set("Content-Type", "application/json")
	status := http.StatusServiceUnavailable
	message := "session stats unavailable"
	switch {
	case errors.Is(err, sql.ErrNoRows):
		status = http.StatusNotFound
		message = "session not found"
	case errors.Is(err, errIndexUnavailable):
		message = "session index is not ready"
	case errors.Is(err, context.Canceled):
		return
	}
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"error": message})
}

func observationsOf(points []sessionObservation) []observation {
	out := make([]observation, len(points))
	for i := range points {
		out[i] = points[i].observation
	}
	return out
}

// observationSources mirrors usageSources in web/src/usage.ts: valid input
// points contribute their origin labels in first-seen order.
func observationSources(points []sessionObservation) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, p := range points {
		if p.Compacted || p.Input == nil {
			continue
		}
		for _, source := range strings.Split(p.Source, "+") {
			if source != "" && !seen[source] {
				seen[source] = true
				out = append(out, source)
			}
		}
	}
	return out
}
