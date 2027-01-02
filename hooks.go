package agents

import (
	"context"
	"errors"
)

// Hooks attaches runtime-only cross-cutting callbacks to one run. It is never
// persisted and is not part of [Host] policy. Hooks shared by concurrent runs
// or parallel reads must be safe for concurrent use and return promptly.
type Hooks struct {
	// AroundModel wraps one model attempt after projection and the BeforeModel
	// guard. call.Turn is a snapshot without Continuation. next must be called
	// at most once with the run context or a context derived from it.
	AroundModel func(ctx context.Context, call ModelCall, next func(context.Context) (Step, error)) (Step, error)

	// AroundTool wraps one authorized tool execution after the BeforeTools
	// guard, corrections and any handoff planning. next executes the exact
	// validated call at most once with the run context or a context derived
	// from it.
	AroundTool func(ctx context.Context, call ToolCall, next func(context.Context) (string, error)) (string, error)

	// OnRunFinish runs once on every normal return of RunWith, Run or Resume,
	// including error and cancellation returns, after the final result and any
	// turn commit or Committed stream have finished, and before RunFinished is
	// emitted. It cannot change result or err. RunID is empty when validation
	// failed before a turn was created or loaded.
	OnRunFinish func(ctx context.Context, summary RunSummary)
}

// ModelCall identifies one model attempt.
type ModelCall struct {
	RunID, AttemptID string
	Step             int
	Turn             Turn // snapshot; Continuation is always nil
}

// ToolCall identifies one call about to enter Execute.
type ToolCall struct {
	RunID       string
	OperationID string // same value as OperationID(ctx); empty without a session
	Step        int
	Call        Call
}

// RunSummary is the terminal snapshot passed to OnRunFinish.
type RunSummary struct {
	RunID  string
	Result Result
	Err    error
}

// ErrHook reports a hook that violated its contract, such as returning
// without calling next or calling next more than once.
var ErrHook = errors.New("agents: invalid hook result")

// opaqueHookError keeps diagnostic text without exposing sentinel errors or
// ToolError values that would reclassify a recorded outcome.
type opaqueHookError struct{ err error }

func (e opaqueHookError) Error() string { return e.err.Error() }

// hookDiagnostic wraps a hook error only when it would otherwise spoof a
// denial or recoverable tool error.
func hookDiagnostic(err error) error {
	if err == nil {
		return nil
	}
	var te *ToolError
	if errors.Is(err, ErrDenied) || errors.As(err, &te) {
		return opaqueHookError{err}
	}
	return err
}

// joinHookErr joins a hook's error onto a next error without letting the hook
// add ErrDenied, a ToolError or model classification sentinels the next error
// did not already carry.
func joinHookErr(base, hook error) error {
	if hook == nil {
		return base
	}
	if base == nil {
		return hook
	}
	var te *ToolError
	spoof := (errors.Is(hook, ErrDenied) && !errors.Is(base, ErrDenied)) ||
		(errors.As(hook, &te) && !errors.As(base, &te)) ||
		(errors.Is(hook, ErrNotSent) && !errors.Is(base, ErrNotSent)) ||
		(errors.Is(hook, ErrModelFailed) && !errors.Is(base, ErrModelFailed))
	if spoof {
		return errors.Join(base, opaqueHookError{hook})
	}
	return errors.Join(base, hook)
}

// onlyHookCtxError reports that every error in err's tree is the run context's
// cancellation, allowing wrappers with diagnostic text.
func onlyHookCtxError(err, target error) bool {
	if err == nil || target == nil || !errors.Is(err, target) {
		return false
	}
	if multi, ok := err.(interface{ Unwrap() []error }); ok {
		for _, child := range multi.Unwrap() {
			if child != nil && !onlyHookCtxError(child, target) {
				return false
			}
		}
		return true
	}
	if single, ok := err.(interface{ Unwrap() error }); ok {
		if child := single.Unwrap(); child != nil {
			return onlyHookCtxError(child, target)
		}
	}
	return true
}

func joinCtxErr(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil && !errors.Is(err, ctxErr) {
		return errors.Join(err, ctxErr)
	}
	return err
}

func joinErr(a, b error) error {
	switch {
	case a == nil:
		return b
	case b == nil:
		return a
	default:
		return errors.Join(a, b)
	}
}

// finishRun calls OnRunFinish before the terminal RunFinished event.
func (c Controls) finishRun(ctx context.Context, runID string, r Result, err error) {
	if c.Hooks != nil && c.Hooks.OnRunFinish != nil {
		c.Hooks.OnRunFinish(ctx, RunSummary{RunID: runID, Result: cloneResult(r), Err: err})
	}
	c.finish(r, err)
}

// finishLockFailure reports a return that never acquired the session writer.
// RunFinished stays suppressed as before.
func (c Controls) finishLockFailure(ctx context.Context, err error) {
	if c.Hooks != nil && c.Hooks.OnRunFinish != nil {
		c.Hooks.OnRunFinish(ctx, RunSummary{Err: err})
	}
}
