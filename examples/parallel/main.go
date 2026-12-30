// Command parallel compares two stock counts over loopback HTTP.
// The plan is fixed. No model, API key or external service is needed.
package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"time"

	"github.com/TokenDanceLab/agent-sdk-go"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	server := httptest.NewServer(catalog())
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	a := inventory(server)
	result, err := a.Run(ctx, "Compare paper and ink.")
	if err != nil {
		return err
	}
	fmt.Println(result.Text)
	return nil
}

// Both reads use fixed destinations. Only the host can add a new one.
func inventory(server *httptest.Server) agents.Agent {
	endpoints := map[string]string{
		"paper": server.URL + "/paper",
		"ink":   server.URL + "/ink",
	}
	return agents.Agent{
		MaxParallelReads:  2,
		IsIndependentRead: func(c agents.Call) bool { return c.Name == "stock" },
		Model: func(_ context.Context, turn agents.Turn) (agents.Step, error) {
			if len(turn.Receipts) == 0 {
				return agents.Step{Calls: []agents.Call{
					{ID: "1", Name: "stock", Input: "paper"},
					{ID: "2", Name: "stock", Input: "ink"},
				}}, nil
			}
			paper, ink := turn.Receipts[0], turn.Receipts[1]
			return agents.Step{Text: fmt.Sprintf("Paper: %s, ink: %s", paper.Output, ink.Output)}, nil
		},
		Execute: func(ctx context.Context, c agents.Call) (string, error) {
			url, ok := endpoints[c.Input]
			if c.Name != "stock" || !ok {
				return "", agents.ErrDenied
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
			if err != nil {
				return "", err
			}
			resp, err := server.Client().Do(req)
			if err != nil {
				return "", err
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				return "", fmt.Errorf("stock: %s", resp.Status)
			}
			b, err := io.ReadAll(resp.Body)
			return string(b), err
		},
	}
}

func catalog() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /paper", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "24") })
	mux.HandleFunc("GET /ink", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "6") })
	return mux
}
