package main

import (
	"context"
	"database/sql"
	"embed"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed web/dist demo/events.json
var assets embed.FS

type Call struct {
	Files      []fileEdit `json:"files,omitempty"`
	location   patchLocation
	Output     *int64  `json:"outputBytes,omitempty"`
	Duration   *int64  `json:"durationMs,omitempty"`
	Pending    bool    `json:"pending,omitempty"`
	ID         int64   `json:"id"`
	Session    string  `json:"session"`
	Project    string  `json:"project"`
	ProjectID  string  `json:"projectId,omitempty"`
	SessionKey string  `json:"sessionKey,omitempty"`
	CallKey    string  `json:"callKey,omitempty"`
	Agent      string  `json:"agent"`
	Subagent   *string `json:"subagent,omitempty"`
	Tool       string  `json:"tool"`
	Kind       string  `json:"kind"`
	OK         *int    `json:"ok"`
	Exit       *int    `json:"exit"`
	Turn       int     `json:"turn"`
	Raw        int64   `json:"raw"`
	Returned   int64   `json:"returned"`
	At         int64   `json:"at"`
}

const limit = 5000

func openJournal(path string) (*sql.DB, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	path = filepath.ToSlash(path)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(1000)"}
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
		var worktree string
		if err := rows.Scan(&c.ID, &c.Session, &worktree, &c.Agent, &c.Subagent, &c.Tool, &c.Kind, &c.OK, &c.Exit, &c.Turn, &c.Raw, &c.Returned, &c.At); err != nil {
			return nil, false, err
		}
		c.Project = projectName(worktree)
		c.ProjectID = projectID(worktree, c.Project)
		c.SessionKey = sessionKey(c.Agent, c.ProjectID, c.Session)
		// The journal only exposes event seq as a stable reference.
		c.CallKey = callKey(c.SessionKey, "seq:"+strconv.FormatInt(c.ID, 10))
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
	registerReviewRoutes(mux, db, sessions)
	registerAnalysisRoutes(mux, db, sessions)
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

func main() {
	port := flag.Int("port", 9527, "local port")
	path := flag.String("db", "", "read an existing Context Mode context.db instead of Codex sessions")
	dir := flag.String("sessions", "", "read Codex JSONL from a custom sessions directory")
	demo := flag.Bool("demo", false, "use embedded synthetic calls only")
	flag.Parse()
	if (*demo && (*dir != "" || *path != "")) || (*dir != "" && *path != "") {
		log.Fatal("choose only one of -demo, -db or -sessions")
	}
	var sessions *sessionReader
	if !*demo && *path == "" {
		root, err := sessionDir(*dir)
		if err != nil {
			log.Fatal(err)
		}
		sessions = &sessionReader{dir: root}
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
	log.Fatal(server.ListenAndServe())
}
