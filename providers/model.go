// Package providers adapts three HTTP model protocols to agents.Model.
// The host selects the protocol and supplies the only allowed credentials.
package providers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"

	"github.com/TokenDanceLab/agent-sdk-go"
)

// Protocol identifies a wire format independently of model or vendor names.
type Protocol string

const (
	ChatCompletions Protocol = "chat"
	Responses       Protocol = "responses"
	Messages        Protocol = "messages"
)

var (
	// ErrConfig reports invalid options. New never probes the network.
	ErrConfig = errors.New("providers: invalid configuration")
	// ErrTransport omits network details that may reveal credentials or addresses.
	ErrTransport = errors.New("providers: request failed")
	// ErrResponse reports an incomplete or unsupported provider response.
	ErrResponse = errors.New("providers: invalid or incomplete response")
)

// StatusError reports an unsuccessful HTTP status without the response body.
type StatusError int

func (s StatusError) Error() string { return fmt.Sprintf("providers: HTTP %d", s) }

// Tool describes a function to the model. The host still validates its arguments.
type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters"`
}

// Config selects one protocol. Supply the trusted base URL including /v1.
// If multiple goroutines share the model, OnText must be safe for concurrent use.
type Config struct {
	Protocol     Protocol
	BaseURL      string
	Model        string
	Instructions string
	Tools        []Tool
	// MaxOutputTokens sets the output budget. Zero uses the provider default
	// for OpenAI protocols and 1024 tokens for Messages.
	MaxOutputTokens int64
	// OnText enables streaming. It receives provisional text synchronously.
	// Returning an error stops the step. Only a successful Run is final.
	OnText func(string) error
}

type tool struct {
	name, description string
	schema            map[string]any
}

type endpoint struct {
	Config
	tools []tool
}

var toolName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// New returns a reusable model callback. Supply a key explicitly or pass an
// empty string for anonymous requests. No provider environment is consulted.
func New(cfg Config, key string) (agents.Model, error) {
	u, err := url.Parse(cfg.BaseURL)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || strings.TrimSpace(cfg.Model) == "" || strings.ContainsAny(key, "\r\n") || cfg.MaxOutputTokens < 0 {
		return nil, ErrConfig
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback())) {
		return nil, ErrConfig
	}
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	e := endpoint{Config: cfg}
	seen := map[string]bool{}
	for _, t := range cfg.Tools {
		var schema map[string]any
		if !toolName.MatchString(t.Name) || seen[t.Name] || json.Unmarshal(t.Parameters, &schema) != nil || schema == nil {
			return nil, ErrConfig
		}
		seen[t.Name] = true
		e.tools = append(e.tools, tool{t.Name, t.Description, schema})
	}
	e.Tools = nil
	var decide agents.Model
	switch cfg.Protocol {
	case ChatCompletions:
		decide = e.chat(key)
	case Responses:
		decide = e.responses(key)
	case Messages:
		decide = e.messages(key)
	default:
		return nil, ErrConfig
	}
	return func(ctx context.Context, t agents.Turn) (agents.Step, error) {
		if err := ctx.Err(); err != nil {
			return agents.Step{}, err
		}
		step, err := decide(ctx, t)
		if ctx.Err() != nil {
			return agents.Step{}, ctx.Err()
		}
		if err != nil {
			return agents.Step{}, err
		}
		if c := step.Call; c != nil {
			b := bytes.TrimSpace([]byte(c.Input))
			if !seen[c.Name] || strings.TrimSpace(c.ID) == "" || len(b) == 0 || b[0] != '{' || !json.Valid(b) {
				return agents.Step{}, ErrResponse
			}
		} else if strings.TrimSpace(step.Text) == "" {
			return agents.Step{}, ErrResponse
		}
		return step, nil
	}, nil
}

func (e endpoint) emit(ctx context.Context, text string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if text != "" {
		return e.OnText(text)
	}
	return nil
}

// A continuation belongs to one Run and never to the shared provider client.
func resume[T any](t agents.Turn) ([]T, agents.Receipt, error) {
	history, ok := t.Continuation.([]T)
	if !ok || len(t.Receipts) == 0 {
		return nil, agents.Receipt{}, ErrResponse
	}
	return history, t.Receipts[len(t.Receipts)-1], nil
}
