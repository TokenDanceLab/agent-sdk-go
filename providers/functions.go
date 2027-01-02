package providers

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
	"reflect"
	"slices"

	"github.com/TokenDanceLab/agent-sdk-go"
	"github.com/google/jsonschema-go/jsonschema"
)

// Function binds the schema a model sees to the Go function that handles it.
// Create one with Func. A function can be shared if its handler can be shared.
type Function struct {
	spec   Tool
	invoke func(context.Context, string) (string, error)
	err    error
}

// Func infers an object schema from the handler's input struct. Use json tags
// for field names and jsonschema tags for descriptions. Fields are required
// unless marked omitempty or omitzero. NewAgent and Bind report setup errors.
// String results pass through unchanged. Other results are encoded as JSON.
func Func[In, Out any](name, description string, handler func(context.Context, In) (Out, error)) Function {
	if handler == nil || !toolName.MatchString(name) || reflect.TypeFor[In]().Kind() != reflect.Struct {
		return Function{err: fmt.Errorf("%w: expected a named function with struct input", ErrConfig)}
	}
	schema, err := jsonschema.For[In](nil)
	if err != nil || schema.Type != "object" {
		return Function{err: fmt.Errorf("%w: cannot infer object schema for %s", ErrConfig, name)}
	}
	valid, err := schema.Resolve(nil)
	if err != nil {
		return Function{err: fmt.Errorf("%w: invalid schema for %s", ErrConfig, name)}
	}
	params, err := json.Marshal(schema)
	if err != nil {
		return Function{err: fmt.Errorf("%w: cannot encode schema for %s", ErrConfig, name)}
	}
	return Function{
		spec: Tool{Name: name, Description: description, Parameters: params},
		invoke: func(ctx context.Context, raw string) (string, error) {
			if ctx.Err() != nil {
				return "", fmt.Errorf("%w: %w", agents.ErrDenied, ctx.Err())
			}
			var data any
			var in In
			b := []byte(raw)
			if err := jsonv2.Unmarshal(b, &data); err != nil {
				return "", agents.Recoverable(fmt.Sprintf("invalid JSON arguments for %s: fix the arguments and try again", name), err)
			}
			if err := valid.Validate(data); err != nil {
				return "", agents.Recoverable(fmt.Sprintf("arguments for %s do not match its schema: fix the arguments and try again", name), err)
			}
			if err := jsonv2.Unmarshal(b, &in, jsonv2.RejectUnknownMembers(true)); err != nil {
				return "", agents.Recoverable(fmt.Sprintf("arguments for %s contain unknown or invalid fields: fix the arguments and try again", name), err)
			}
			out, err := handler(ctx, in)
			if err != nil {
				return "", err
			}
			if s, ok := any(out).(string); ok {
				return s, nil
			}
			encoded, err := json.Marshal(out)
			if err != nil {
				return "", fmt.Errorf("providers: cannot encode result from %s", name)
			}
			return string(encoded), nil
		},
	}
}

// Bind returns matching tool definitions and an executor for a custom model.
// Use NewAgent to connect them to a supported protocol in one step.
func Bind(functions ...Function) ([]Tool, func(context.Context, agents.Call) (string, error), error) {
	catalog, err := (Catalog{}).With(functions)
	if err != nil {
		return nil, nil, err
	}
	tools := make([]Tool, 0, len(functions))
	for _, f := range functions {
		spec := f.spec
		spec.Parameters = slices.Clone(spec.Parameters)
		tools = append(tools, spec)
	}
	return tools, func(ctx context.Context, c agents.Call) (string, error) {
		f, ok := catalog.tools[c.Name]
		if !ok {
			return "", agents.ErrDenied
		}
		return f.invoke(ctx, c.Input)
	}, nil
}

// NewAgent connects typed functions to a model. Leave cfg.Tools empty.
// For hand-written schemas and a custom executor, use New and agents.Agent.
func NewAgent(cfg Config, key string, functions ...Function) (agents.Agent, error) {
	if len(cfg.Tools) != 0 {
		return agents.Agent{}, fmt.Errorf("%w: pass functions instead of Config.Tools to NewAgent", ErrConfig)
	}
	tools, execute, err := Bind(functions...)
	if err != nil {
		return agents.Agent{}, err
	}
	cfg.Tools = tools
	model, err := New(cfg, key)
	if err != nil {
		return agents.Agent{}, err
	}
	return agents.Agent{Model: model, Execute: execute}, nil
}
