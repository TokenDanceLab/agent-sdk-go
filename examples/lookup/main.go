// Command lookup runs a scripted model against a small in-memory catalog.
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/TokenDanceLab/agent-sdk-go"
)

func main() {
	a := agents.Agent{Model: plan, Execute: lookup}
	result, err := a.Run(context.Background(), "paper")
	if err != nil {
		fmt.Fprintln(os.Stderr, "lookup failed")
		os.Exit(1)
	}
	fmt.Println(result.Text)
}

func plan(_ context.Context, turn agents.Turn) (agents.Step, error) {
	if len(turn.Receipts) == 0 {
		return agents.Step{Calls: []agents.Call{{ID: "item-1", Name: "stock", Input: turn.Prompt}}}, nil
	}
	receipt := turn.Receipts[0]
	return agents.Step{Text: receipt.Call.Input + " in stock: " + receipt.Output}, nil
}

func lookup(_ context.Context, call agents.Call) (string, error) {
	stock := map[string]string{"paper": "24", "ink": "6"}
	count, ok := stock[call.Input]
	if call.Name != "stock" || !ok {
		return "", agents.ErrDenied
	}
	return count, nil
}
