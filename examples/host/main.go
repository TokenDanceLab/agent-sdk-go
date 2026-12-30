// Command host embeds the agent loop in a small application with an approval
// gate and a simulated remote ledger. It needs no provider or credentials.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/TokenDanceLab/agent-sdk-go"
)

// The application owns the transaction. Here the records live in memory
// across session handles. Use a transactional store for process recovery.
type journal struct {
	cursor  []byte
	entries [][]byte
}

func (j *journal) Load() ([]byte, [][]byte, error) { return j.cursor, j.entries, nil }
func (j *journal) Commit(cursor, entry []byte) error {
	j.cursor = cursor
	if entry != nil {
		j.entries = append(j.entries, entry)
	}
	return nil
}
func (*journal) Close() error { return nil }

func main() {
	if err := demo(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func demo() error {
	ctx := context.Background()
	store := new(journal)
	chat, err := agents.OpenSession(store)
	if err != nil {
		return err
	}
	approved := false
	writes, requests := 0, 0
	ledger := map[string]agents.ModelResolution{}
	agent := agents.Agent{
		Model: func(ctx context.Context, t agents.Turn) (agents.Step, error) {
			requests++
			id := agents.AttemptID(ctx)
			if len(t.Receipts) == 0 {
				return agents.Step{Calls: []agents.Call{{ID: "order", Name: "reserve", Input: "6 packs"}}}, nil
			}
			// The service completed the request. Its reply never reached the caller.
			ledger[id] = agents.ModelResolution{
				Status: agents.ModelConfirmed,
				Step:   agents.Step{Text: "Reserved " + t.Receipts[0].Output + "."},
				Report: agents.ModelReport{Usage: &agents.Usage{InputTokens: 20, OutputTokens: 5}},
			}
			return agents.Step{}, errors.New("reply lost")
		},
		Execute: func(ctx context.Context, c agents.Call) (string, error) {
			if !approved || c.Name != "reserve" || c.Input != "6 packs" || agents.OperationID(ctx) == "" {
				return "", agents.ErrDenied
			}
			writes++
			return c.Input, nil
		},
	}
	controls := agents.Controls{Host: &agents.Host{
		Before: func(_ context.Context, a agents.Action) (*agents.Correction, error) {
			if a.Kind == agents.BeforeTools && !approved {
				return nil, agents.ErrPaused
			}
			return nil, nil
		},
	}}
	if _, err = chat.RunWith(ctx, agent, "Reserve six packs.", controls); !errors.Is(err, agents.ErrPaused) || writes != 0 {
		return errors.New("approval gate failed")
	}
	fmt.Println("Waiting for approval. No reservations yet.")
	approved = true
	if _, err = chat.Resume(ctx, agent, controls); !errors.Is(err, agents.ErrModelUnresolved) {
		return errors.New("expected a lost model reply")
	}
	if err = chat.Close(); err != nil {
		return err
	}

	chat, err = agents.OpenSession(store)
	if err != nil {
		return err
	}
	defer chat.Close()
	id := chat.Pending().OpenAttempt
	outcome, ok := ledger[id]
	if !ok {
		return errors.New("check the request at the service")
	}
	if err := chat.ResolveModel(id, outcome); err != nil {
		return err
	}
	fmt.Println("Recovered the answer from the original request.")
	result, err := chat.Resume(ctx, agent, controls)
	if err != nil {
		return err
	}
	if writes != 1 || requests != 2 || len(result.Attempts) != 2 {
		return errors.New("unexpected dispatch count")
	}
	fmt.Printf("%s %d model requests, %d reservation.\n", result.Text, requests, writes)
	return nil
}
