package providers_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/TokenDanceLab/agent-sdk-go"
	"github.com/TokenDanceLab/agent-sdk-go/providers"
)

type product struct {
	Item  string `json:"item" jsonschema:"Product name"`
	Shelf int    `json:"shelf,omitempty"`
}

func TestTypedRoundTrip(t *testing.T) {
	for _, p := range protocols {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", p, stream), func(t *testing.T) {
				batch, final := multiFrames(p, stream)
				var n atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body, _ := io.ReadAll(r.Body)
					var data struct {
						Tools []struct {
							Name     string
							Function struct {
								Name       string
								Parameters json.RawMessage
							}
							Parameters json.RawMessage
							Input      json.RawMessage `json:"input_schema"`
						}
					}
					if json.Unmarshal(body, &data) != nil || len(data.Tools) != 1 {
						t.Error("missing tool")
						return
					}
					tool := data.Tools[0]
					name, schema := tool.Name, tool.Parameters
					switch p {
					case providers.ChatCompletions:
						name, schema = tool.Function.Name, tool.Function.Parameters
					case providers.Messages:
						schema = tool.Input
					}
					var spec struct {
						Required   []string
						Properties map[string]struct{ Type, Description string }
					}
					if name != "stock" || json.Unmarshal(schema, &spec) != nil || len(spec.Required) != 1 || spec.Required[0] != "item" || spec.Properties["item"].Description != "Product name" || spec.Properties["shelf"].Type != "integer" {
						t.Errorf("unexpected tool %s %s", name, schema)
					}
					if stream {
						w.Header().Set("Content-Type", "text/event-stream")
					} else {
						w.Header().Set("Content-Type", "application/json")
					}
					if n.Add(1) == 1 {
						io.WriteString(w, batch)
						return
					}
					if !strings.Contains(string(body), "paper:24") || !strings.Contains(string(body), "ink:6") {
						t.Error("missing typed results")
					}
					io.WriteString(w, final)
				}))
				defer srv.Close()
				cfg := config(srv.URL)
				cfg.Tools = nil
				cfg.Protocol = p
				cfg.AllowMultipleCalls = true
				if stream {
					cfg.OnText = func(string) error { return nil }
				}
				f := providers.Func("stock", "Find stock", func(_ context.Context, args product) (string, error) {
					return args.Item + ":" + map[string]string{"paper": "24", "ink": "6"}[args.Item], nil
				})
				a, err := providers.NewAgent(cfg, "", f)
				if err != nil {
					t.Fatal(err)
				}
				a.MaxParallelReads = 2
				a.IsIndependentRead = func(c agents.Call) bool { return c.Name == "stock" }
				r, err := a.Run(t.Context(), "compare stock")
				if err != nil || r.Text != "24" || len(r.Receipts) != 2 || r.Receipts[0].Output != "paper:24" || r.Receipts[1].Output != "ink:6" || n.Load() != 2 {
					t.Fatalf("%+v %v", r, err)
				}
			})
		}
	}
}

func TestTypedInput(t *testing.T) {
	type transfer struct {
		From  product `json:"from"`
		Count uint64  `json:"count"`
	}
	var calls int
	f := providers.Func("move", "Move stock", func(_ context.Context, x transfer) (transfer, error) { calls++; return x, nil })
	defs, run, err := providers.Bind(f)
	if err != nil {
		t.Fatal(err)
	}
	// A caller can customize its own copy of the schema.
	defs[0].Parameters[0] = '!'
	defs, _, err = providers.Bind(f)
	if err != nil || !json.Valid(defs[0].Parameters) {
		t.Fatal("shared schema")
	}
	const ok = `{"from":{"item":"A"},"count":9007199254740993}`
	for _, raw := range []string{"", "null", "[]", "{}", ok + "{}", `{"from":{},"count":0}`, `{"from":{"item":null},"count":0}`,
		`{"from":{"item":"A"},"Count":0}`, `{"from":{"item":"A"},"count":-2}`, `{"from":{"item":"A","bad":0},"count":1}`, `{"from":{"item":"A"},"count":0,"count":1}`, `{"from":{"item":"A"},"count":"1"}`} {
		var te *agents.ToolError
		if _, err := run(t.Context(), agents.Call{Name: "move", Input: raw}); !errors.As(err, &te) || errors.Is(err, agents.ErrDenied) {
			t.Errorf("expected recoverable error for %s, got %v", raw, err)
		}
	}
	if _, err := run(t.Context(), agents.Call{Name: "other", Input: ok}); !errors.Is(err, agents.ErrDenied) {
		t.Error(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, raw := range []string{ok, "{}"} {
		if _, err := run(ctx, agents.Call{Name: "move", Input: raw}); !errors.Is(err, context.Canceled) || !errors.Is(err, agents.ErrDenied) {
			t.Errorf("canceled %s: %v", raw, err)
		}
	}
	out, err := run(t.Context(), agents.Call{Name: "move", Input: ok})
	if err != nil || out != ok || calls != 1 {
		t.Fatalf("calls=%d %s %v", calls, out, err)
	}
}

func TestFunctionErrors(t *testing.T) {
	cfg := config("https://example.invalid")
	if _, err := providers.NewAgent(cfg, ""); !errors.Is(err, providers.ErrConfig) {
		t.Error("accepted unbound tool")
	}
	cfg.Tools = nil
	f := providers.Func("f", "", func(context.Context, struct{}) (int, error) { return 42, nil })
	for _, set := range [][]providers.Function{
		{{}}, {f, f}, {providers.Func[product, string]("stock", "", nil)},
		{providers.Func("", "", func(context.Context, product) (int, error) { return 0, nil })},
		{providers.Func("bad", "", func(context.Context, int) (int, error) { return 0, nil })},
		{providers.Func("bad", "", func(context.Context, struct{ C chan int }) (int, error) { return 0, nil })},
	} {
		if _, err := providers.NewAgent(cfg, "", set...); !errors.Is(err, providers.ErrConfig) {
			t.Errorf("configuration accepted: %v", err)
		}
	}
	failure := errors.New("lost reply")
	for _, tc := range []struct {
		name    string
		err     error
		unknown bool
	}{
		{"denied", agents.ErrDenied, false}, {"failure", failure, true}, {"result encoding", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, exec, err := providers.Bind(providers.Func("submit", "", func(context.Context, struct{}) (chan int, error) { return nil, tc.err }))
			if err != nil {
				t.Fatal(err)
			}
			a := agents.Agent{Execute: exec, Model: func(context.Context, agents.Turn) (agents.Step, error) {
				return agents.Step{Calls: []agents.Call{{ID: "1", Name: "submit", Input: "{}"}}}, nil
			}}
			got, err := a.Run(t.Context(), "submit")
			if err == nil || tc.err != nil && !errors.Is(err, tc.err) || (got.Unconfirmed != nil) != tc.unknown || len(got.Receipts) != 0 {
				t.Fatalf("%+v %v", got, err)
			}
		})
	}
}
