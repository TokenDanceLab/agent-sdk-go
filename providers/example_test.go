package providers_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"

	"github.com/TokenDanceLab/agent-sdk-go"
	"github.com/TokenDanceLab/agent-sdk-go/providers"
)

func ExampleNew() {
	// A local fixture keeps the example runnable without an account.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hello"}]}]}`)
	}))
	defer server.Close()

	model, err := providers.New(providers.Config{
		Protocol: providers.Responses,
		BaseURL:  server.URL + "/v1",
		Model:    "demo",
	}, "")
	if err != nil {
		panic(err)
	}
	a := agents.Agent{Model: model}
	result, err := a.Run(context.Background(), "Say hello")
	if err != nil {
		panic(err)
	}
	fmt.Println(result.Text)
	// Output: Hello
}
