package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// The first handler cannot finish until both HTTP requests have arrived.
func TestIndependentRequests(t *testing.T) {
	ink := make(chan struct{})
	handler := catalog()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/paper":
			select {
			case <-ink:
			case <-r.Context().Done():
				return
			}
		case "/ink":
			close(ink)
		}
		handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	r, err := inventory(server).Run(ctx, "Compare stock.")
	if err != nil || r.Text != "Paper: 24, ink: 6" {
		t.Fatalf("result=%+v err=%v", r, err)
	}
}

// BenchmarkStockHTTP models two independent services with 10 ms of latency
// per request. The transport is real loopback HTTP. The latency is synthetic.
func BenchmarkStockHTTP(b *testing.B) {
	handler := catalog()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(10 * time.Millisecond)
		handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	for _, limit := range []int{1, 2} {
		b.Run(fmt.Sprintf("limit=%d", limit), func(b *testing.B) {
			a := inventory(server)
			a.MaxParallelReads = limit
			for b.Loop() {
				r, err := a.Run(b.Context(), "Compare stock.")
				if err != nil || r.Text != "Paper: 24, ink: 6" {
					b.Fatalf("result=%+v err=%v", r, err)
				}
			}
		})
	}
}
