package main

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed web/dist demo/events.json
var assets embed.FS

type Call struct {
	sessionKeys
	CallKey  string     `json:"callKey,omitempty"`
	Files    []fileEdit `json:"files,omitempty"`
	location patchLocation
	Output   *int64  `json:"outputBytes,omitempty"`
	Duration *int64  `json:"durationMs,omitempty"`
	Pending  bool    `json:"pending,omitempty"`
	ID       int64   `json:"id"`
	Session  string  `json:"session"`
	Project  string  `json:"project"`
	Agent    string  `json:"agent"`
	Subagent *string `json:"subagent,omitempty"`
	Tool     string  `json:"tool"`
	Kind     string  `json:"kind"`
	OK       *int    `json:"ok"`
	Exit     *int    `json:"exit"`
	Turn     int     `json:"turn"`
	Raw      int64   `json:"raw"`
	Returned int64   `json:"returned"`
	At       int64   `json:"at"`
}

const limit = 5000

func openJournal(path string) (*sql.DB, error) {
	return openSQLite(path, "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(1000)")
}

func openSQLite(path, options string) (*sql.DB, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	path = filepath.ToSlash(path)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	uri := url.URL{Scheme: "file", Path: path, RawQuery: options}
	return sql.Open("sqlite", uri.String())
}

// Match ctx_stats' call filter. Do not fetch body, key, path or call arguments.
func calls(ctx context.Context, db *sql.DB) ([]Call, bool, error) {
	rows, err := db.QueryContext(ctx, `SELECT seq,session_id,worktree,agent,subagent,tool,kind,ok,exit_code,turn,sandbox_bytes,returned_bytes,created_at
 FROM events WHERE tool IS NOT NULL AND kind <> 'cost' AND tool <> 'ctx_stats'
 ORDER BY seq DESC LIMIT ?`, limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	result := []Call{}
	for rows.Next() {
		if len(result) == limit {
			return result, true, nil
		}
		var c Call
		if err := rows.Scan(&c.ID, &c.Session, &c.Project, &c.Agent, &c.Subagent, &c.Tool, &c.Kind, &c.OK, &c.Exit, &c.Turn, &c.Raw, &c.Returned, &c.At); err != nil {
			return nil, false, err
		}
		c.sessionKeys = keysForSession(c.Agent, c.Project, c.Session)
		c.CallKey = stableKey("journal", c.SessionKey, strconv.FormatInt(c.ID, 10))
		c.Project = projectName(c.Project)
		result = append(result, c)
	}
	return result, false, rows.Err()
}

func projectName(path string) string { return filepath.Base(strings.ReplaceAll(path, `\`, "/")) }

func handler(addr string, db *sql.DB, sessions *sessionReader) http.Handler {
	web, err := fs.Sub(assets, "web/dist")
	if err != nil {
		panic(err)
	}
	mux := http.NewServeMux()
	registerTraceRoutes(mux, db, sessions)
	registerAnalysisRoutes(mux, sessions.readSession)
	registerLearningRoutes(mux, sessions)
	mux.Handle("GET /", http.FileServerFS(web))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != addr || r.Header.Get("Sec-Fetch-Site") == "cross-site" && strings.HasPrefix(r.URL.Path, "/api/") {
			http.Error(w, "local access only", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'")
		mux.ServeHTTP(w, r)
	})
}

func registerTraceRoutes(mux *http.ServeMux, db *sql.DB, sessions *sessionReader) {
	mux.HandleFunc("GET /api/index/status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(sessions.indexStatus())
	})
	if sessions != nil {
		mux.HandleFunc("POST /api/changes/{id}/{index}", sessions.serveDiff)
		if sessions.index != nil {
			mux.HandleFunc("GET /api/live/status", sessions.serveLiveStatus)
			mux.HandleFunc("GET /api/events", sessions.serveEvents)
			mux.HandleFunc("GET /api/sessions", sessions.serveSessions)
			mux.HandleFunc("GET /api/sessions/{id}/calls", sessions.serveSessionCalls)
			mux.HandleFunc("GET /api/sessions/{id}/snapshot", sessions.serveSessionSnapshot)
		}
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

func main() {
	port := flag.Int("port", 9527, "local port")
	path := flag.String("db", "", "read an existing Context Mode context.db instead of Codex sessions")
	dir := flag.String("sessions", "", "read Codex JSONL from a custom sessions directory")
	index := flag.String("index", "", "initialize a separate SQLite index for explicit -sessions")
	demo := flag.Bool("demo", false, "use embedded synthetic calls only")
	flag.Parse()
	if (*demo && (*dir != "" || *path != "")) || (*dir != "" && *path != "") {
		log.Fatal("choose only one of -demo, -db or -sessions")
	}
	if *index != "" && *dir == "" {
		log.Fatal("-index requires -sessions")
	}
	var sessions *sessionReader
	if !*demo && *path == "" {
		root, err := sessionDir(*dir)
		if err != nil {
			log.Fatal(err)
		}
		sessions = &sessionReader{dir: root}
		if *index != "" {
			sessions.index = startIndex(*index)
		}
	}
	var db *sql.DB
	if *path != "" {
		var err error
		db, err = openJournal(*path)
		if err != nil {
			log.Fatal(err)
		}
		defer db.Close()
	}
	addr := "127.0.0.1:" + strconv.Itoa(*port)
	fmt.Printf("Agent Trace  http://%s/\n", addr)
	server := http.Server{Addr: addr, Handler: handler(addr, db, sessions), ReadHeaderTimeout: 5 * time.Second}
	if sessions == nil || sessions.index == nil {
		log.Fatal(server.ListenAndServe())
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := sessions.serveIndexed(ctx, &server); err != nil {
		log.Fatal(err)
	}
}
