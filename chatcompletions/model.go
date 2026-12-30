// Package chatcompletions connects an Agent to a Chat Completions endpoint.
// It supports text and one function call per decision. The host supplies the
// executor and decides which operations are permitted.
package chatcompletions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/TokenDanceLab/agent-sdk-go"
)

var (
	// ErrConfig reports an invalid endpoint, model, key, or tool definition.
	ErrConfig = errors.New("chatcompletions: invalid configuration")
	// ErrTransport hides network details that could include sensitive URLs.
	ErrTransport = errors.New("chatcompletions: request failed")
	// ErrResponse reports an incomplete or unsupported provider response.
	ErrResponse = errors.New("chatcompletions: invalid or incomplete response")
)

// StatusError reports a non-200 status without copying the response body.
type StatusError int

func (s StatusError) Error() string {
	return fmt.Sprintf("chatcompletions: HTTP %d", s)
}

// Tool describes a function to the model. Parameters is a JSON schema object.
// The executor must validate the actual arguments before taking action.
type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters"`
}

// Config describes one trusted endpoint. Use a separate key per endpoint.
type Config struct {
	// BaseURL includes the version prefix, for example https://example.org/v1.
	// Only loopback addresses may use plain HTTP.
	BaseURL      string
	Model        string
	Instructions string
	Tools        []Tool
	// OnText enables streaming. It receives provisional text synchronously.
	// Returning an error aborts the step. Only a successful Run is final.
	OnText func(string) error
}

type definition struct {
	Type     string `json:"type"`
	Function Tool   `json:"function"`
}

type request struct {
	Model    string       `json:"model"`
	Messages []message    `json:"messages"`
	Tools    []definition `json:"tools,omitempty"`
	Parallel *bool        `json:"parallel_tool_calls,omitempty"`
	Stream   bool         `json:"stream"`
}

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
	Calls   []call `json:"tool_calls,omitempty"`
	CallID  string `json:"tool_call_id,omitempty"`
}

type call struct {
	Index    int    `json:"index,omitempty"`
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

var toolName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func object(b []byte) bool {
	b = bytes.TrimSpace(b)
	return len(b) > 0 && b[0] == '{' && json.Valid(b)
}

// New prepares a model callback without contacting the endpoint. Pass an empty
// key for a server that requires no authentication. Requests have a 90-second
// timeout, respect the run context and never follow redirects.
func New(cfg Config, key string) (agents.Model, error) {
	u, err := url.Parse(cfg.BaseURL)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || strings.TrimSpace(cfg.Model) == "" || strings.ContainsAny(key, "\r\n") {
		return nil, ErrConfig
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback())) {
		return nil, ErrConfig
	}
	endpoint := u.JoinPath("chat/completions").String()
	names := make(map[string]bool)
	var tools []definition
	for _, tool := range cfg.Tools {
		if !toolName.MatchString(tool.Name) || names[tool.Name] || !object(tool.Parameters) {
			return nil, ErrConfig
		}
		names[tool.Name] = true
		tool.Parameters = bytes.Clone(tool.Parameters)
		tools = append(tools, definition{"function", tool})
	}
	client := &http.Client{
		Timeout:       90 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	return func(ctx context.Context, turn agents.Turn) (agents.Step, error) {
		r := request{Model: cfg.Model, Tools: tools, Stream: cfg.OnText != nil}
		if len(tools) > 0 {
			r.Parallel = new(bool)
		}
		if cfg.Instructions != "" {
			r.Messages = append(r.Messages, message{Role: "system", Content: cfg.Instructions})
		}
		r.Messages = append(r.Messages, message{Role: "user", Content: turn.Prompt})
		for _, rec := range turn.Receipts {
			c := call{Type: "function", ID: rec.Call.ID}
			c.Function.Name, c.Function.Arguments = rec.Call.Name, rec.Call.Input
			r.Messages = append(r.Messages, message{Role: "assistant", Calls: []call{c}},
				message{Role: "tool", CallID: c.ID, Content: rec.Output})
		}
		body, err := json.Marshal(r)
		if err != nil {
			return agents.Step{}, ErrConfig
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			return agents.Step{}, ErrConfig
		}
		req.Header.Set("Content-Type", "application/json")
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		if r.Stream {
			req.Header.Set("Accept", "text/event-stream")
		}
		resp, err := client.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return agents.Step{}, ctx.Err()
			}
			return agents.Step{}, ErrTransport
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return agents.Step{}, StatusError(resp.StatusCode)
		}
		step, err := decode(ctx, resp, cfg.OnText, names)
		if ctx.Err() != nil {
			return agents.Step{}, ctx.Err()
		}
		return step, err
	}, nil
}
