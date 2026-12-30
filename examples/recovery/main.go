// Command recovery demonstrates checking a write at its destination after
// losing the acknowledgement. No account, server or model is needed.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/TokenDanceLab/agent-sdk-go"
	"github.com/TokenDanceLab/agent-sdk-go/sessionfile"
)

func main() {
	if err := demo(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func demo() error {
	dir, err := os.MkdirTemp("", "orders-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	log := filepath.Join(dir, "confirmed")
	path := filepath.Join(dir, "session.db")
	chat, err := sessionfile.Open(path)
	if err != nil {
		return err
	}
	ctx := context.Background()
	order := agents.Call{ID: "reservation", Name: "reserve", Input: "6 packs"}
	lost := errors.New("lost acknowledgement")
	agent := agents.Agent{
		Model: func(_ context.Context, t agents.Turn) (agents.Step, error) {
			if len(t.Receipts) == 0 {
				return agents.Step{Calls: []agents.Call{order}}, nil
			}
			return agents.Step{Text: t.Receipts[0].Output}, nil
		},
		Execute: func(ctx context.Context, c agents.Call) (string, error) {
			f, err := os.OpenFile(log, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
			if err != nil {
				return "", err
			}
			defer f.Close()
			if _, err = fmt.Fprintln(f, agents.OperationID(ctx)); err != nil {
				return "", err
			}
			if err = f.Sync(); err != nil {
				return "", err
			}
			return "", lost
		},
	}
	_, runErr := chat.Run(ctx, agent, "Reserve 6 packs.")
	if err = chat.Close(); err != nil {
		return err
	}
	if !errors.Is(runErr, lost) {
		return errors.New("expected a lost reply")
	}
	fmt.Println("Reservation written. Reply lost.")

	chat, err = sessionfile.Open(path)
	if err != nil {
		return err
	}
	defer chat.Close()
	if _, err = chat.Resume(ctx, agent, agents.Controls{}); !errors.Is(err, agents.ErrUnresolved) {
		return errors.New("expected a reconciliation request")
	}
	p := chat.Pending()
	fmt.Println("Session reopened. Checking the original reservation.")
	// A real application can look up this same key in its order service.
	key := p.RunID + "/" + order.ID
	b, err := os.ReadFile(log)
	if err != nil || strings.TrimSpace(string(b)) != key {
		return errors.New("reservation is unverified")
	}
	if err = chat.Resolve(p.RunID, agents.Receipt{Call: order, Output: "6 packs reserved."}); err != nil {
		return err
	}
	result, err := chat.Resume(ctx, agent, agents.Controls{})
	if err != nil {
		return err
	}
	b, err = os.ReadFile(log)
	if err != nil || strings.TrimSpace(string(b)) != key {
		return errors.New("unexpected second write")
	}
	fmt.Println(result.Text, "One write.")
	return nil
}
