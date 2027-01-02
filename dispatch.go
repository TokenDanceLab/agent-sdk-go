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
	err        error // returned failure, including hook diagnostics
	classify   error // classification source; defaults to err
	confirmErr error // confirmed success that still stops the run
	panicValue any
}

func (a Agent) executeGroup(ctx context.Context, x *execution, calls []Call) error {
	if len(calls) == 1 {
		out := a.execute(ctx, x, calls[0])
		return x.record(ctx, a.MaxToolOutputBytes, calls, []outcome{out})
	}
	results := make([]outcome, len(calls))
	var wg sync.WaitGroup
	for i, c := range calls {
		wg.Go(func() {
			defer func() { results[i].panicValue = recover() }()
			results[i] = a.execute(ctx, x, c)
		})
	}
	wg.Wait()
	for _, row := range results {
		if row.panicValue != nil {
			panic(row.panicValue)
		}
	}
	return x.record(ctx, a.MaxToolOutputBytes, calls, results)
}

func (a Agent) execute(ctx context.Context, x *execution, c Call) (out outcome) {
	opID := ""
	if x.session != nil {
		if err := ctx.Err(); err != nil {
			out.err = errors.Join(ErrDenied, err)
			return out
		}
		opID = x.RunID + "/" + c.ID
		ctx = context.WithValue(ctx, operationKey{}, opID)
	}
	h := x.control.Hooks
	if h == nil || h.AroundTool == nil {
		out.output, out.err = a.Execute(ctx, c)
		return out
	}
	call := ToolCall{RunID: x.RunID, OperationID: opID, Step: x.Result.Steps, Call: c}
	called := 0
	var firstOut string
	var firstErr error
	next := func(nctx context.Context) (string, error) {
		called++
		if called > 1 {
			return "", ErrHook
		}
		if opID != "" {
			// OperationID(ctx) stays identical in the hook and in Execute even
			// when the hook passes a context that does not derive from the run.
			nctx = context.WithValue(nctx, operationKey{}, opID)
		}
		output, err := a.Execute(nctx, c)
		firstOut, firstErr = output, err
		return output, err
	}
	output, hookErr := h.AroundTool(ctx, call, next)
	if called == 0 {
		err := hookErr
		if err == nil {
			err = errors.Join(ErrHook, ErrDenied)
		}
		return outcome{err: joinCtxErr(ctx, err), classify: err}
	}
	if firstErr != nil {
		ret := firstErr
		if hookErr != nil {
			ret = joinHookErr(firstErr, hookErr)
		}
		return outcome{err: joinCtxErr(ctx, ret), classify: firstErr}
	}
	if hookErr == nil {
		return outcome{output: output}
	}
	ctxErr := ctx.Err()
	if onlyHookCtxError(hookErr, ctxErr) {
		confirmed := output
		if confirmed == "" {
			confirmed = firstOut
		}
		return outcome{output: confirmed, confirmErr: ctxErr}
	}
	classify := hookDiagnostic(hookErr)
	ret := classify
	if ctxErr != nil && !errors.Is(ret, ctxErr) {
		ret = errors.Join(ret, ctxErr)
	}
	return outcome{err: ret, classify: classify}
}

func (r *Result) uncertain(c Call) {
	if r.Unconfirmed == nil {
		r.Unconfirmed = &c
	} else {
		r.AdditionalUnconfirmed = append(r.AdditionalUnconfirmed, c)
	}
}

func (x *execution) record(ctx context.Context, maxOutputBytes int, calls []Call, results []outcome) error {
	var failure, stop error
	kinds := make([]EventKind, len(results))
	handoffErrored := false
	for i, item := range results {
		if item.err == nil {
			x.Result.Receipts = append(x.Result.Receipts, Receipt{
				Call:        calls[i],
				Output:      item.output,
				ModelOutput: boundOutput(item.output, maxOutputBytes),
			})
			kinds[i] = ToolConfirmed
			if item.confirmErr != nil {
				stop = joinErr(stop, item.confirmErr)
			}
			continue
		}
		classify := item.classify
		if classify == nil {
			classify = item.err
		}
		if msg, ok := recoverableToolError(ctx, classify); ok {
			x.Result.Receipts = append(x.Result.Receipts, Receipt{
				Call:        calls[i],
				Output:      msg,
				Status:      ReceiptError,
				ModelOutput: boundOutput(msg, maxOutputBytes),
			})
			kinds[i] = ToolErrored
			if x.Intent != nil {
				handoffErrored = true
			}
			continue
		}
		if !errors.Is(classify, ErrDenied) {
			x.Result.uncertain(calls[i])
			kinds[i] = ToolUnconfirmed
		} else {
			kinds[i] = ToolDenied
		}
		err := item.err
		var te *ToolError
		if ctx.Err() != nil && errors.As(err, &te) && !errors.Is(err, ctx.Err()) {
			err = errors.Join(ctx.Err(), err)
		}
		failure = joinErr(failure, err)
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
	} else if handoffErrored {
		x.Waiting = nil
		x.Intent = nil
	} else if transferring {
		x.confirmHandoff()
	}
	// Observers may terminate the process. First persist all sibling outcomes.
	if err := x.save(); err != nil {
		return errors.Join(err, failure, stop)
	}
	for i := range results {
		x.control.emit(kinds[i], x.Result.Steps, calls[i])
	}
	if failure != nil || transferring {
		x.control.skip(x.Result.Steps, remaining)
	}
	return joinErr(failure, stop)
}
