package main

import (
	"crypto/sha256"
	"encoding/hex"
	"path"
	"strings"
)

// Stable identities are derived only from identifiers the host already
// provides: host (agent), project path, session ID and call ID. File scan
// order and the numeric Call.ID never participate in a key.
const keyHexLen = 16

func digestKey(parts ...string) string {
	h := sha256.New()
	for _, part := range parts {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:keyHexLen]
}

func normalizePath(p string) string {
	p = strings.TrimSpace(strings.ReplaceAll(p, `\`, "/"))
	if p == "" {
		return ""
	}
	if cleaned := path.Clean(p); cleaned != "." {
		return cleaned
	}
	return ""
}

// projectID separates same-named projects without exposing their local paths.
// A source without a directory path falls back to its display name.
func projectID(sourcePath, name string) string {
	if p := normalizePath(sourcePath); p != "" {
		return "prj_" + digestKey("project", p)
	}
	if name == "" {
		name = "未指定项目"
	}
	return "prj_" + digestKey("project-name", name)
}

func hostName(agent string) string {
	if agent == "" {
		return "codex"
	}
	return agent
}

func sessionKey(host, project, session string) string {
	return "ses_" + digestKey("session", hostName(host), project, session)
}

func callKey(session, call string) string {
	return "cal_" + digestKey("call", session, call)
}

// legacySessionKey keeps the pre-D01 composite key for sources that do not
// carry a stable sessionKey yet.
func legacySessionKey(project, session, host string) string {
	return project + "\x00" + session + "\x00" + hostName(host)
}
