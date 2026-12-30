package chatcompletions_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"

	"github.com/TokenDanceLab/agent-sdk-go"
	"github.com/TokenDanceLab/agent-sdk-go/chatcompletions"
)

func ExampleNew() {
	// A local fixture keeps the example runnable without an account.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"Hello"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()

	model, err := chatcompletions.New(chatcompletions.Config{
		BaseURL: server.URL + "/v1",
		Model:   "demo",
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
