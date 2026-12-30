// Command live runs the stock example against a Chat Completions endpoint.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/TokenDanceLab/agent-sdk-go"
	"github.com/TokenDanceLab/agent-sdk-go/providers"
)

func main() {
	protocol := flag.String("protocol", "chat", "chat, responses, or messages")
	stream := flag.Bool("stream", false, "show each text fragment as it arrives")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, providers.Protocol(*protocol), *stream); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, protocol providers.Protocol, stream bool) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cfg := providers.Config{
		Protocol:     protocol,
		BaseURL:      os.Getenv("AGENT_BASE_URL"),
		Model:        os.Getenv("AGENT_MODEL"),
		Instructions: "Use the stock tool exactly once to find the quantity. Then answer with the quantity in a short sentence.",
		Tools: []providers.Tool{{
			Name: "stock", Description: "Look up the available quantity of a product.",
			Parameters: json.RawMessage(`{"type":"object","properties":{"item":{"type":"string","enum":["paper","ink"]}},"required":["item"],"additionalProperties":false}`),
		}},
	}
	if cfg.BaseURL == "" || cfg.Model == "" {
		return errors.New("set AGENT_BASE_URL and AGENT_MODEL")
	}
	if stream {
		cfg.OnText = func(fragment string) error {
			_, err := fmt.Printf("delta %q\n", fragment)
			return err
		}
	}
	model, err := providers.New(cfg, os.Getenv("AGENT_API_KEY"))
	if err != nil {
		return err
	}
	requests := 0
	a := agents.Agent{
		Model: func(ctx context.Context, t agents.Turn) (agents.Step, error) {
			requests++
			return model(ctx, t)
		},
		Execute:  lookup,
		MaxSteps: 3,
	}
	result, err := a.Run(ctx, "How many units of paper are in stock?")
	fmt.Printf("Model requests: %d. Confirmed tool calls: %d.\n", requests, len(result.Receipts))
	if err != nil {
		return err
	}
	if len(result.Receipts) != 1 || result.Receipts[0].Output != "24" {
		return errors.New("expected one confirmed lookup for paper")
	}
	fmt.Printf("Answer: %q\n", result.Text)
	return nil
}

func lookup(_ context.Context, call agents.Call) (string, error) {
	var args map[string]string
	if call.Name != "stock" || json.Unmarshal([]byte(call.Input), &args) != nil || len(args) != 1 {
		return "", agents.ErrDenied
	}
	stock := map[string]string{"paper": "24", "ink": "6"}
	count, ok := stock[args["item"]]
	if !ok {
		return "", agents.ErrDenied
	}
	return count, nil
}
