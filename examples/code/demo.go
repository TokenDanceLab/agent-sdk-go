package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/TokenDanceLab/agent-sdk-go"
	"github.com/TokenDanceLab/agent-sdk-go/providers"
)

// The demo scripts the decisions. Every tool runs against an actual file.
func demo(ctx context.Context, out io.Writer) error {
	dir, err := os.MkdirTemp("", "agent-stock-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	const sample = "package orders\n\nconst available = 24\n\nfunc canShip(packs int) bool {\n\treturn packs <= available\n}\n"
	if err := root.WriteFile("orders.go", []byte(sample), 0600); err != nil {
		return err
	}

	_, execute, err := providers.Bind(project{root}.tools()...)
	if err != nil {
		return err
	}
	fmt.Fprintln(out, "TokenDance Agent SDK   /   offline demo   /   scripted decisions")
	agent := agents.Agent{Execute: execute, Model: func(_ context.Context, t agents.Turn) (agents.Step, error) {
		if len(t.Receipts) == 0 {
			return agents.Step{Calls: []agents.Call{{ID: "find", Name: "search", Input: `{"text":"canShip"}`}}}, nil
		}
		return agents.Step{Text: t.Receipts[0].Output}, nil
	}}
	const question = "Where is canShip defined?"
	fmt.Fprintln(out, "\n> "+question)
	found, err := agent.RunWith(ctx, question, progress(out, nil))
	if err != nil {
		return err
	}
	fmt.Fprintln(out, found.Text)
	path, _, ok := strings.Cut(found.Text, ":")
	if !ok || path != "orders.go" {
		return errors.New("could not locate the shipping rule")
	}

	agent.Model = func(_ context.Context, t agents.Turn) (agents.Step, error) {
		if len(t.Receipts) == 0 {
			args := fmt.Sprintf(`{"path":%q}`, path)
			return agents.Step{Calls: []agents.Call{
				{ID: "source", Name: "read", Input: args},
				{ID: "check", Name: "gofmt", Input: args},
			}}, nil
		}
		return agents.Step{Text: t.Receipts[0].Output + "\ngofmt   " + t.Receipts[1].Output}, nil
	}
	agent.MaxParallelReads = 2
	agent.IsIndependentRead = independent
	const follow = "Show me that file and check its formatting."
	fmt.Fprintln(out, "\n> "+follow)
	answer, err := agent.RunWith(ctx, follow, progress(out, nil))
	if err != nil {
		return err
	}
	fmt.Fprintln(out, "\n"+strings.ReplaceAll(answer.Text, "\t", "    "))
	return nil
}
