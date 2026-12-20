package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// progress reads what Claude Code prints with --output-format stream-json and
// writes what it says and does to w, a line at a time. A line that is not
// Claude Code's is written as it is.
type progress struct {
	w    io.Writer
	rest []byte // a line not ended yet
	skip bool   // until the next line
	last string // what Claude said last
	plan bool   // the run counts toward a Claude plan's limits, so has no price
}

// maxEvent bounds an event held back; a longer one is left out.
const maxEvent = 32 << 20

func (p *progress) Write(b []byte) (int, error) {
	p.rest = append(p.rest, b...)
	for {
		line, rest, ended := bytes.Cut(p.rest, []byte("\n"))
		if !ended {
			break
		}
		if !p.skip {
			if err := p.line(line); err != nil {
				return 0, err
			}
		}
		p.skip, p.rest = false, rest
	}
	if len(p.rest) > maxEvent {
		p.skip, p.rest = true, nil
	}
	return len(b), nil
}

// Flush writes a last line that has no end.
func (p *progress) Flush() error {
	line := p.rest
	p.rest = nil
	if len(line) == 0 || p.skip {
		return nil
	}
	return p.line(line)
}

type event struct {
	Type    string `json:"type"`
	Parent  string `json:"parent_tool_use_id"`
	Message struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	Subtype string  `json:"subtype"`
	IsError bool    `json:"is_error"`
	Result  string  `json:"result"`
	Turns   int     `json:"num_turns"`
	Cost    float64 `json:"total_cost_usd"`
}

func (p *progress) line(line []byte) error {
	var e event
	if !bytes.HasPrefix(line, []byte("{")) || json.Unmarshal(line, &e) != nil || e.Type == "" {
		return p.print(string(line))
	}
	switch e.Type {
	case "assistant":
		var blocks []struct {
			Type  string         `json:"type"`
			Text  string         `json:"text"`
			Name  string         `json:"name"`
			Input map[string]any `json:"input"`
		}
		if json.Unmarshal(e.Message.Content, &blocks) != nil {
			return nil
		}
		for _, b := range blocks {
			var err error
			switch {
			case b.Type == "text" && e.Parent == "" && b.Text != "":
				p.last = b.Text
				err = p.print(b.Text)
			case b.Type == "tool_use" && e.Parent == "":
				err = p.print("> " + b.Name + summary(b.Input))
			case b.Type == "tool_use":
				err = p.print("  > " + b.Name + summary(b.Input))
			}
			if err != nil {
				return err
			}
		}
	case "result":
		if e.IsError || e.Subtype != "success" {
			why := e.Subtype
			if why == "success" { // the run went through, to an error
				why = e.Result
			}
			if why != p.last {
				if err := p.print("Claude Code failed: " + why); err != nil {
					return err
				}
			}
		}
		if p.plan {
			return p.print(fmt.Sprintf("Claude Code: %d turns, on the Claude plan", e.Turns))
		}
		return p.print(fmt.Sprintf("Claude Code: %d turns, about $%.2f", e.Turns, e.Cost))
	}
	return nil
}

// summary is the part of a tool's input that says most, on one short line.
func summary(input map[string]any) string {
	for _, name := range []string{"command", "file_path", "pattern", "description"} {
		if s, _ := input[name].(string); s != "" {
			first, _, more := strings.Cut(strings.TrimSpace(s), "\n")
			if r := []rune(first); len(r) > 120 {
				first, more = string(r[:120]), true
			}
			if more {
				first += " ..."
			}
			return " " + first
		}
	}
	return ""
}

func (p *progress) print(text string) error {
	_, err := io.WriteString(p.w, strip(strings.TrimRight(text, "\n"))+"\n")
	return err
}
