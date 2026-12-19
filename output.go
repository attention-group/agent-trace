package main

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
)

func (c *Call) finish(exit *int, status string) {
	c.Pending = false
	if exit != nil {
		c.Exit = exit
		ok := 0
		if *exit == 0 {
			ok = 1
		}
		c.OK = &ok
	} else if c.Exit == nil {
		switch status {
		case "completed", "success":
			ok := 1
			c.OK = &ok
		case "failed", "error":
			ok := 0
			c.OK = &ok
		}
	}
}

// Count only logged text. Never send the tool output or arguments to the UI.
func (c *Call) completeOutput(raw json.RawMessage) {
	c.Pending = false
	var parts []struct {
		Text string `json:"text"`
	}
	if len(raw) == 0 || string(raw) == "null" {
		return
	}
	switch raw[0] {
	case '"':
		var text string
		if json.Unmarshal(raw, &text) != nil {
			return
		}
		n := int64(len(text))
		c.Output = &n
		c.result(text)
	case '[':
		if json.Unmarshal(raw, &parts) != nil {
			return
		}
		var n int64
		for _, part := range parts {
			n += int64(len(part.Text))
			if len(parts) == 1 {
				c.result(part.Text)
			}
		}
		c.Output = &n
	case '{':
		c.result(string(raw))
	}
}

var exitHeader = regexp.MustCompile(`^(?:Exit code: |(?:Chunk ID: [^\n]+\n)?(?:Wall time: [^\n]+\n)?Process exited with code )(-?[0-9]+)(?:\r?\n|$)`)

func (c *Call) result(text string) {
	if text == "" {
		return
	}
	if text[0] == '{' {
		var meta struct {
			Exit     *int `json:"exit_code"`
			Metadata struct {
				Exit *int `json:"exit_code"`
			} `json:"metadata"`
			IsError *bool `json:"isError"`
		}
		if json.Unmarshal([]byte(text), &meta) != nil {
			return
		}
		if meta.Exit == nil {
			meta.Exit = meta.Metadata.Exit
		}
		if meta.Exit != nil {
			c.finish(meta.Exit, "")
		} else if meta.IsError != nil {
			if *meta.IsError {
				c.finish(nil, "failed")
			} else {
				c.finish(nil, "completed")
			}
		}
		return
	}
	if c.Kind != "cmd" && c.Tool != "write_stdin" && c.Tool != "exec" {
		return
	}
	if m := exitHeader.FindStringSubmatch(strings.ReplaceAll(text[:min(len(text), 256)], "\r\n", "\n")); m != nil {
		if code, err := strconv.Atoi(m[1]); err == nil {
			c.finish(&code, "")
		}
	}
}
