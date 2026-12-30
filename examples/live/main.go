// Command live runs a typed stock lookup against a model endpoint.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/TokenDanceLab/agent-sdk-go"
	"github.com/TokenDanceLab/agent-sdk-go/providers"
)

type Product struct {
	Item string `json:"item" jsonschema:"Product code, either paper or ink"`
}

func stock(_ context.Context, p Product) (int, error) {
	count, ok := map[string]int{"paper": 24, "ink": 6}[p.Item]
	if !ok {
		return 0, agents.ErrDenied
	}
	return count, nil
}

func run(ctx context.Context, cfg providers.Config, key string, stream bool) error {
	if cfg.BaseURL == "" || cfg.Model == "" {
		return errors.New("set AGENT_BASE_URL and AGENT_MODEL")
	}
	var preview strings.Builder
	if stream {
		cfg.OnText = func(part string) error {
			preview.WriteString(part)
			_, err := fmt.Print(part)
			return err
		}
	}
	agent, err := providers.NewAgent(cfg, key,
		providers.Func("stock", "Look up how many packs are available.", stock))
	if err != nil {
		return err
	}

	result, err := agent.Run(ctx, "Can we ship 30 packs of paper?")
	if err != nil {
		return err
	}
	if len(result.Receipts) == 0 {
		return errors.New("the model did not check inventory")
	}
	if preview.Len() > 0 {
		fmt.Println()
	}
	if !strings.HasSuffix(preview.String(), result.Text) {
		fmt.Println(result.Text)
	}
	return nil
}

func main() {
	protocol := flag.String("protocol", "chat", "chat, responses, or messages")
	stream := flag.Bool("stream", false, "show model text as it arrives")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cfg := providers.Config{
		Protocol: providers.Protocol(*protocol), BaseURL: os.Getenv("AGENT_BASE_URL"), Model: os.Getenv("AGENT_MODEL"),
		Instructions: "Check stock before answering. Report any shortage.",
	}
	if err := run(ctx, cfg, os.Getenv("AGENT_API_KEY"), *stream); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
