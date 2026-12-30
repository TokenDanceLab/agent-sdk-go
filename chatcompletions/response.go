package chatcompletions

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/TokenDanceLab/agent-sdk-go"
)

const maxBytes = 4 << 20

type choice struct {
	Index   int      `json:"index"`
	Message *message `json:"message"`
	Delta   *message `json:"delta"`
	Finish  string   `json:"finish_reason"`
}

type answer struct {
	text, args             strings.Builder
	id, name, kind, finish string
	hasCall                bool
}

// Only complete frames reach the accumulator. Never dispatch from a delta.
func (a *answer) add(data []byte, onText func(string) error) error {
	var frame struct {
		Choices []choice        `json:"choices"`
		Error   json.RawMessage `json:"error"`
		Usage   json.RawMessage `json:"usage"`
	}
	if json.Unmarshal(data, &frame) != nil || len(frame.Error) > 0 && string(frame.Error) != "null" {
		return ErrResponse
	}
	if len(frame.Choices) == 0 && len(frame.Usage) > 0 && a.finish != "" {
		return nil
	}
	if len(frame.Choices) != 1 || frame.Choices[0].Index != 0 || a.finish != "" {
		return ErrResponse
	}
	ch := frame.Choices[0]
	m := ch.Message
	if onText != nil {
		m = ch.Delta
	}
	if m == nil || m.Role != "" && m.Role != "assistant" || len(m.Calls) > 1 {
		return ErrResponse
	}
	if len(m.Calls) == 1 {
		c := m.Calls[0]
		if c.Index != 0 || c.ID != "" && a.id != "" || c.Type != "" && c.Type != "function" ||
			c.Function.Name != "" && a.name != "" {
			return ErrResponse
		}
		a.hasCall = true
		if c.ID != "" {
			a.id = c.ID
		}
		if c.Type != "" {
			a.kind = c.Type
		}
		if c.Function.Name != "" {
			a.name = c.Function.Name
		}
		a.args.WriteString(c.Function.Arguments)
	}
	if m.Content != "" {
		a.text.WriteString(m.Content)
		if onText != nil {
			if err := onText(m.Content); err != nil {
				return err
			}
		}
	}
	a.finish = ch.Finish
	return nil
}

func (a *answer) step(names map[string]bool) (agents.Step, error) {
	switch a.finish {
	case "stop":
		if !a.hasCall && strings.TrimSpace(a.text.String()) != "" {
			return agents.Step{Text: a.text.String()}, nil
		}
	case "tool_calls":
		if a.text.Len() == 0 && a.kind == "function" && names[a.name] &&
			strings.TrimSpace(a.id) != "" && object([]byte(a.args.String())) {
			return agents.Step{Call: &agents.Call{ID: a.id, Name: a.name, Input: a.args.String()}}, nil
		}
	}
	return agents.Step{}, ErrResponse
}

func decode(ctx context.Context, resp *http.Response, onText func(string) error, names map[string]bool) (agents.Step, error) {
	kind, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil {
		return agents.Step{}, ErrResponse
	}
	body := &io.LimitedReader{R: resp.Body, N: maxBytes + 1}
	var a answer
	if onText == nil {
		if kind != "application/json" {
			return agents.Step{}, ErrResponse
		}
		b, err := io.ReadAll(body)
		if err != nil || body.N == 0 || a.add(b, nil) != nil {
			return agents.Step{}, ErrResponse
		}
		return a.step(names)
	}
	if kind != "text/event-stream" {
		return agents.Step{}, ErrResponse
	}

	scanner := bufio.NewScanner(body)
	scanner.Buffer(nil, maxBytes)
	var event []byte
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return agents.Step{}, err
		}
		line := scanner.Bytes()
		if len(line) != 0 {
			if data, ok := bytes.CutPrefix(line, []byte("data:")); ok {
				event = append(event, bytes.TrimPrefix(data, []byte(" "))...)
				event = append(event, '\n')
			}
			continue
		}
		if len(event) == 0 {
			continue
		}
		if bytes.Equal(bytes.TrimSpace(event), []byte("[DONE]")) {
			if body.N == 0 {
				return agents.Step{}, ErrResponse
			}
			return a.step(names)
		}
		if err := a.add(event, onText); err != nil {
			return agents.Step{}, err
		}
		event = event[:0]
	}
	return agents.Step{}, ErrResponse
}
