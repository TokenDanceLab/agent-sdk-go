package providers_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"

	"github.com/TokenDanceLab/agent-sdk-go"
	"github.com/TokenDanceLab/agent-sdk-go/providers"
)

// ExampleNewAgent uses a local Responses endpoint so it can run without a key.
func ExampleNewAgent() {
	type Product struct {
		Item string `json:"item"`
	}
	stock := func(_ context.Context, p Product) (int, error) {
		if p.Item != "paper" {
			return 0, agents.ErrDenied
		}
		return 24, nil
	}

	server := stockEndpoint()
	defer server.Close()

	cfg := providers.Config{Protocol: providers.Responses, BaseURL: server.URL + "/v1", Model: "demo"}
	checkStock := providers.Func("stock", "Look up available packs.", stock)
	agent, err := providers.NewAgent(cfg, "", checkStock)
	if err != nil {
		panic(err)
	}
	result, err := agent.Run(context.Background(), "Can we ship 30 packs of paper?")
	if err != nil {
		panic(err)
	}
	fmt.Println(result.Text)
	// Output: Ship 24 now. Short by 6.
}

// stockEndpoint asks for stock, then calculates the shortage from the tool
// result in the second request. No credentials or external service are needed.
func stockEndpoint() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Input []struct{ Type, Output string }
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid input", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		for _, item := range req.Input {
			if item.Type == "function_call_output" {
				count, err := strconv.Atoi(item.Output)
				if err != nil {
					http.Error(w, "invalid stock", http.StatusBadRequest)
					return
				}
				fmt.Fprintf(w, `{"status":"completed","output":[{"type":"message","role":"assistant",
					"content":[{"type":"output_text","text":"Ship %d now. Short by %d."}]}]}`, count, 30-count)
				return
			}
		}
		fmt.Fprint(w, `{"status":"completed","output":[{"type":"function_call",
			"call_id":"order","name":"stock","arguments":"{\"item\":\"paper\"}"}]}`)
	}))
}
