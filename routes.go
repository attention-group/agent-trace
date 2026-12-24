package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"log"
	"net/http"
	"time"
)

// registerReviewRoutes is the routing entry for module A (call snapshot,
// review timeline and patch readback). Later A modules (pagination, live
// monitoring and alerts) register their endpoints here.
func registerReviewRoutes(mux *http.ServeMux, db *sql.DB, sessions *sessionReader) {
	if sessions != nil {
		mux.HandleFunc("POST /api/changes/{id}/{index}", sessions.serveDiff)
	}
	mux.HandleFunc("GET /api/calls", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if sessions != nil {
			snapshot, err := sessions.snapshot(r.Context())
			if err != nil {
				http.Error(w, "无法读取 Codex 会话目录，请检查目录是否存在、访问权限或 -sessions 参数。", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(snapshot)
			return
		}
		var data any
		var truncated bool
		if db == nil {
			sample, _ := assets.ReadFile("demo/events.json")
			data = json.RawMessage(sample)
		} else {
			ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
			defer cancel()
			records, more, err := calls(ctx, db)
			if err != nil {
				log.Print(err)
				http.Error(w, "无法读取事件。请检查数据库路径、权限和 Context Mode 表结构。", http.StatusServiceUnavailable)
				return
			}
			data, truncated = records, more
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"demo": db == nil, "calls": data, "truncated": truncated})
	})
}
