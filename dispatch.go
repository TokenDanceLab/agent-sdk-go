package agents

import (
	"context"
	"errors"
	"sync"
)

type operationKey struct{}

// OperationID identifies the session run and exact call during Execute.
// It is empty outside a session. The destination must record or deduplicate
// the key for it to support reconciliation or idempotent writes.
func OperationID(ctx context.Context) string {
	id, _ := ctx.Value(operationKey{}).(string)
	return id
}

func (a Agent) dispatch(ctx context.Context, x *execution) error {
	width := a.groupSize(x.Waiting, x.HandoffTool)
	step := x.Result.Steps
	for len(x.Waiting) > 0 {
		if err := ctx.Err(); err != nil {
			x.control.skip(step, x.Waiting)
			return err
		}
		if took, err := x.take(ctx, step, ""); err != nil || took {
			return err
		}
		if a.Execute == nil {
			denied := x.Waiting
			x.Waiting = nil
			if err := x.save(); err != nil {
				return err
			}
			x.control.emit(ToolDenied, step, denied[0])
			x.control.skip(step, denied[1:])
			return ErrDenied
		}
		group := x.Waiting[:min(width, len(x.Waiting))]
		for _, c := range group {
			x.control.emit(ToolRequested, step, c)
			if err := ctx.Err(); err != nil {
				x.control.skip(step, x.Waiting)
				return err
			}
			if took, err := x.take(ctx, step, ""); err != nil || took {
				return err
			}
		}
		if took, err := x.guard(ctx, BeforeTools, step, group, nil); took || err != nil {
			return err
		}
		// Authorization may have waited while the user changed course.
		if took, err := x.take(ctx, step, ""); took || err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if group[0].Name == x.HandoffTool {
			if err := x.planHandoff(ctx, group[0]); err != nil || x.Intent == nil {
				return err
			}
		}
		// Publish intent before the first possible effect, never after it.
		x.InFlight = len(group)
		if err := x.save(); err != nil {
			return err
		}
		if err := a.executeGroup(ctx, x, group); err != nil {
			x.control.skip(step, x.Waiting)
			return err
		}
	}
	return nil
}

func (a Agent) groupSize(calls []Call, handoffTool string) int {
	if len(calls) < 2 || a.MaxParallelReads < 2 || a.IsIndependentRead == nil || a.Execute == nil {
		return 1
	}
	for _, c := range calls {
		if c.Name == handoffTool || !a.IsIndependentRead(c) {
			return 1
		}
	}
	return a.MaxParallelReads
}

type outcome struct {
	output     string
	err        error
	panicValue any
}

func (a Agent) executeGroup(ctx context.Context, x *execution, calls []Call) error {
	if len(calls) == 1 {
		out, err := a.execute(ctx, x, calls[0])
		return x.record(calls, []outcome{{output: out, err: err}})
	}
	results := make([]outcome, len(calls))
	var wg sync.WaitGroup
	for i, c := range calls {
		wg.Go(func() {
			defer func() { results[i].panicValue = recover() }()
			results[i].output, results[i].err = a.execute(ctx, x, c)
		})
	}
	wg.Wait()
	for _, row := range results {
		if row.panicValue != nil {
			panic(row.panicValue)
		}
	}
	return x.record(calls, results)
}

func (a Agent) execute(ctx context.Context, x *execution, c Call) (string, error) {
	if x.session != nil {
		if err := ctx.Err(); err != nil {
			return "", errors.Join(ErrDenied, err)
		}
		ctx = context.WithValue(ctx, operationKey{}, x.RunID+"/"+c.ID)
	}
	return a.Execute(ctx, c)
}

func (r *Result) uncertain(c Call) {
	if r.Unconfirmed == nil {
		r.Unconfirmed = &c
	} else {
		r.AdditionalUnconfirmed = append(r.AdditionalUnconfirmed, c)
	}
}

func (x *execution) record(calls []Call, results []outcome) error {
	var failure error
	for i, item := range results {
		if item.err == nil {
			x.Result.Receipts = append(x.Result.Receipts, Receipt{Call: calls[i], Output: item.output})
			continue
		}
		if !errors.Is(item.err, ErrDenied) {
			x.Result.uncertain(calls[i])
		}
		if failure == nil {
			failure = item.err
		} else {
			failure = errors.Join(failure, item.err)
		}
	}
	x.InFlight = 0
	x.Waiting = x.Waiting[len(calls):]
	remaining := x.Waiting
	transferring := x.Intent != nil
	if failure != nil {
		x.Waiting = nil
		if x.Result.Unconfirmed == nil {
			x.Intent = nil
		}
	} else if transferring {
		x.confirmHandoff()
	}
	// Observers may terminate the process. First persist all sibling outcomes.
	if err := x.save(); err != nil {
		return errors.Join(err, failure)
	}
	for i, item := range results {
		kind := ToolConfirmed
		if errors.Is(item.err, ErrDenied) {
			kind = ToolDenied
		} else if item.err != nil {
			kind = ToolUnconfirmed
		}
		x.control.emit(kind, x.Result.Steps, calls[i])
	}
	if failure != nil || transferring {
		x.control.skip(x.Result.Steps, remaining)
	}
	return failure
}
