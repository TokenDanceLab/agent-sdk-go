package agents

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
)

// Validate the entire decision before classifying or executing any call.
func (a Agent) dispatch(ctx context.Context, control Controls, r *Result, seen map[string]bool, proposed []Call) error {
	calls := slices.Clone(proposed)
	for _, call := range calls {
		if strings.TrimSpace(call.ID) == "" || strings.TrimSpace(call.Name) == "" {
			return ErrInvalidStep
		}
		if seen[call.ID] {
			return ErrDuplicateCall
		}
		seen[call.ID] = true
	}

	width := a.groupSize(calls)
	for len(calls) > 0 {
		if ctx.Err() != nil || control.take(ctx, r, r.Steps, "") {
			control.skip(r.Steps, calls)
			return ctx.Err()
		}
		if a.Execute == nil {
			control.emit(ToolDenied, r.Steps, calls[0])
			control.skip(r.Steps, calls[1:])
			return ErrDenied
		}

		// A correction during preparation can still stop the whole group.
		group := calls[:min(width, len(calls))]
		for _, call := range group {
			control.emit(ToolRequested, r.Steps, call)
			if ctx.Err() != nil || control.take(ctx, r, r.Steps, "") {
				control.skip(r.Steps, calls)
				return ctx.Err()
			}
		}
		calls = calls[len(group):]
		if err := a.executeGroup(ctx, control, r, group); err != nil {
			control.skip(r.Steps, calls)
			return err
		}
	}
	return nil
}

func (a Agent) groupSize(calls []Call) int {
	if len(calls) < 2 || a.MaxParallelReads < 2 || a.IsIndependentRead == nil || a.Execute == nil {
		return 1
	}
	for _, c := range calls {
		if !a.IsIndependentRead(c) {
			return 1
		}
	}
	return a.MaxParallelReads
}

// Only Execute runs on workers. Join before updating history, emitting events
// or taking another correction so the model always sees a confirmed prefix.
func (a Agent) executeGroup(ctx context.Context, control Controls, r *Result, calls []Call) error {
	if len(calls) == 1 {
		output, err := a.Execute(ctx, calls[0])
		r.record(control, calls[0], output, err)
		return err
	}

	results := make([]struct {
		output     string
		err        error
		panicValue any
	}, len(calls))
	var wg sync.WaitGroup
	for i, c := range calls {
		wg.Go(func() {
			// Keep a host's recovery boundary on the Run goroutine.
			defer func() { results[i].panicValue = recover() }()
			results[i].output, results[i].err = a.Execute(ctx, c)
		})
	}
	wg.Wait()

	var failures []error
	for i, x := range results {
		if x.panicValue != nil {
			panic(x.panicValue)
		}
		r.record(control, calls[i], x.output, x.err)
		if x.err != nil {
			failures = append(failures, x.err)
		}
	}
	return errors.Join(failures...)
}

func (r *Result) record(control Controls, call Call, output string, err error) {
	switch {
	case err == nil:
		r.Receipts = append(r.Receipts, Receipt{Call: call, Output: output})
		control.emit(ToolConfirmed, r.Steps, call)
	case errors.Is(err, ErrDenied):
		control.emit(ToolDenied, r.Steps, call)
	default:
		if r.Unconfirmed == nil {
			r.Unconfirmed = &call
		} else {
			r.AdditionalUnconfirmed = append(r.AdditionalUnconfirmed, call)
		}
		control.emit(ToolUnconfirmed, r.Steps, call)
	}
}
