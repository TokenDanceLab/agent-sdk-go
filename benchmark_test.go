package agents_test

import (
	"context"
	"fmt"
	"strconv"
	"testing"

	"github.com/TokenDanceLab/agent-sdk-go"
)

// BenchmarkRun measures the loop and receipt snapshots with no network or disk I/O.
func BenchmarkRun(b *testing.B) {
	for _, calls := range []int{0, 1, 7, 32} {
		b.Run(fmt.Sprintf("calls=%d", calls), func(b *testing.B) {
			steps := make([]agents.Step, calls+1)
			for i := range calls {
				steps[i] = agents.Step{Calls: []agents.Call{{ID: strconv.Itoa(i), Name: "stock", Input: "paper"}}}
			}
			steps[calls] = agents.Step{Text: "done"}
			a := agents.Agent{
				MaxSteps: len(steps),
				Model:    func(_ context.Context, t agents.Turn) (agents.Step, error) { return steps[len(t.Receipts)], nil },
				Execute:  func(context.Context, agents.Call) (string, error) { return "24", nil },
			}
			ctx := context.Background()
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				got, err := a.Run(ctx, "paper")
				if err != nil || len(got.Receipts) != calls {
					b.Fatal("incomplete turn", err)
				}
			}
		})
	}
}
