package agents

import (
	"context"
	"errors"
	"slices"
	"strings"
)

// HandoffPolicy reserves one tool name for a change of control. Plan selects
// an allowed target and input without performing the tool's external effect.
// Execute still checks authority and confirms the operation. Resolve returns
// the current model and tools for a target, including on resume. It must not
// run the agent. The initiating agent owns the run's step and call budgets.
type HandoffPolicy struct {
	Tool    string
	Plan    func(context.Context, Call) (Handoff, error)
	Resolve func(context.Context, string) (Agent, error)
}

// Handoff is the complete input approved by the host for the next agent.
// The prompt is stored in the private journal, separate from user corrections.
type Handoff struct {
	Target string
	Prompt string
}

// Transfer records a confirmed handoff. AfterReceipts and AfterInputs mark
// where the recipient's view starts in the full run audit. The transfer
// receipt itself belongs to the sender. Use [Result.CurrentView] or the last
// transfer even when a run returns an error or the recipient has no receipts yet.
type Transfer struct {
	Handoff
	CallID                           string
	Step, AfterReceipts, AfterInputs int
	Skipped                          []string
}

// AgentView is the current agent's view of a [Result], starting after the last
// confirmed [Transfer] (or at the start of the run when no transfer occurred).
// Returned slices are independent copies, and each Input.AfterReceipts is
// indexed relative to Receipts in this view, matching [Turn].
type AgentView struct {
	Target   string
	Prompt   string
	Receipts []Receipt
	Inputs   []Input
}

// CurrentView returns an independent view of the current agent's receipts and
// locally indexed inputs without mutating Result. It works for completed,
// errored, and canceled runs. When no transfer occurred, Target and Prompt are
// empty and the view spans the full Result.
func (r Result) CurrentView() AgentView {
	tr := r.lastTransfer()
	if tr == nil {
		return AgentView{
			Receipts: slices.Clone(r.Receipts),
			Inputs:   slices.Clone(r.Inputs),
		}
	}
	afterReceipts := min(max(tr.AfterReceipts, 0), len(r.Receipts))
	afterInputs := min(max(tr.AfterInputs, 0), len(r.Inputs))
	inputs := slices.Clone(r.Inputs[afterInputs:])
	for i := range inputs {
		inputs[i].AfterReceipts = max(0, inputs[i].AfterReceipts-afterReceipts)
	}
	return AgentView{
		Target:   tr.Target,
		Prompt:   tr.Prompt,
		Receipts: slices.Clone(r.Receipts[afterReceipts:]),
		Inputs:   inputs,
	}
}

// ErrTargetUnavailable leaves the transfer intact for a later rebind.
var ErrTargetUnavailable = errors.New("agents: handoff target unavailable")

// configureHandoffs locks the meaning of admitted tool calls across restarts.
func (x *execution) configureHandoffs() error {
	var policy *HandoffPolicy
	if h := x.control.Host; h != nil {
		policy = h.Handoffs
	}
	if x.HandoffTool != "" && (policy == nil || policy.Tool != x.HandoffTool) {
		return ErrHostRequired
	}
	if policy != nil {
		if strings.TrimSpace(policy.Tool) == "" || policy.Plan == nil || policy.Resolve == nil {
			return ErrConfig
		}
		if x.HandoffTool == "" && len(x.Seen) > 0 {
			return ErrConfig
		}
		x.HandoffTool = policy.Tool
	}
	return nil
}

func (x *execution) planHandoff(ctx context.Context, c Call) error {
	plan, err := x.control.Host.Handoffs.Plan(ctx, c)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, ErrPaused) {
		return err
	}
	if err != nil || !plan.valid() {
		return x.record(ctx, 0, []Call{c}, []outcome{{err: errors.Join(ErrDenied, err)}})
	}
	if taken, err := x.take(ctx, x.Result.Steps, ""); err != nil || taken {
		return err
	}
	t := &Transfer{Handoff: plan, CallID: c.ID, Step: x.Result.Steps, AfterInputs: len(x.Result.Inputs)}
	for _, call := range x.Waiting[1:] {
		t.Skipped = append(t.Skipped, call.ID)
	}
	x.Intent = t
	return nil
}

func (p Handoff) valid() bool {
	return strings.TrimSpace(p.Target) != "" && strings.TrimSpace(p.Prompt) != ""
}

// confirmHandoff is part of the receipt commit, including Session.Resolve.
func (r *checkpoint) confirmHandoff() {
	r.Intent.AfterReceipts = len(r.Result.Receipts)
	r.Result.Transfers = append(r.Result.Transfers, *r.Intent)
	r.Intent = nil
	r.Waiting = nil
}

func (r *Result) lastTransfer() *Transfer {
	if len(r.Transfers) == 0 {
		return nil
	}
	return &r.Transfers[len(r.Transfers)-1]
}

func (x *execution) bind(ctx context.Context) (Agent, error) {
	if err := ctx.Err(); err != nil {
		return Agent{}, err
	}
	target := x.Result.lastTransfer().Target
	a, err := x.control.Host.Handoffs.Resolve(ctx, target)
	if ctx.Err() != nil {
		return Agent{}, ctx.Err()
	}
	if err != nil || a.Model == nil || a.MaxParallelReads < 0 || a.MaxToolOutputBytes < 0 {
		return Agent{}, errors.Join(ErrTargetUnavailable, err)
	}
	a.MaxSteps, a.MaxCalls = x.MaxSteps, x.MaxCalls
	x.history = Conversation{}
	x.projection = nil
	return a, nil
}

// The authoritative result remains intact. Indices in the model-facing
// view count only receipts the current agent is allowed to see.
func (x *execution) visibleInputs() []Input {
	if tr := x.Result.lastTransfer(); tr != nil {
		inputs := slices.Clone(x.Result.Inputs[tr.AfterInputs:])
		for i := range inputs {
			inputs[i].AfterReceipts -= tr.AfterReceipts
		}
		return inputs
	}
	return slices.Clone(x.Result.Inputs)
}

func (r *Result) validTransfers() bool {
	lastStep, lastReceipt, lastInput := 0, 0, 0
	for _, tr := range r.Transfers {
		if !tr.Handoff.valid() || tr.Step <= lastStep || tr.Step > r.Steps ||
			tr.AfterReceipts <= lastReceipt || tr.AfterReceipts > len(r.Receipts) ||
			tr.AfterInputs < lastInput || tr.AfterInputs > len(r.Inputs) ||
			tr.CallID == "" || tr.CallID != r.Receipts[tr.AfterReceipts-1].Call.ID {
			return false
		}
		if tr.AfterInputs > 0 && r.Inputs[tr.AfterInputs-1].AfterReceipts >= tr.AfterReceipts {
			return false
		}
		if tr.AfterInputs < len(r.Inputs) && r.Inputs[tr.AfterInputs].AfterReceipts < tr.AfterReceipts {
			return false
		}
		lastStep, lastReceipt, lastInput = tr.Step, tr.AfterReceipts, tr.AfterInputs
	}
	return true
}

func (r *checkpoint) validHandoffs() bool {
	if r.HandoffTool == "" {
		return r.Intent == nil && len(r.Result.Transfers) == 0
	}
	if r.Policy&hosted == 0 || !r.Result.validTransfers() {
		return false
	}
	// Each acknowledged transfer tool has exactly one visibility boundary.
	n := 0
	for i, receipt := range r.Result.Receipts {
		if receipt.Call.Name != r.HandoffTool || receipt.Status == ReceiptError {
			continue
		}
		if n >= len(r.Result.Transfers) || r.Result.Transfers[n].AfterReceipts != i+1 {
			return false
		}
		n++
	}
	if n != len(r.Result.Transfers) {
		return false
	}
	if r.Intent == nil {
		for _, c := range r.Waiting[:r.InFlight] {
			if c.Name == r.HandoffTool {
				return false
			}
		}
		for _, c := range r.Unresolved() {
			if c.Name == r.HandoffTool {
				return false
			}
		}
		return true
	}
	if !r.Intent.Handoff.valid() || r.Intent.Step != r.Result.Steps || r.Intent.AfterInputs != len(r.Result.Inputs) || r.Intent.AfterReceipts != 0 {
		return false
	}
	var c Call
	switch {
	case r.InFlight == 1 && r.Result.Unconfirmed == nil:
		c = r.Waiting[0]
		if len(r.Intent.Skipped) != len(r.Waiting)-1 {
			return false
		}
		for i, call := range r.Waiting[1:] {
			if r.Intent.Skipped[i] != call.ID {
				return false
			}
		}
	case r.InFlight == 0 && len(r.Waiting) == 0 && r.Result.Unconfirmed != nil && len(r.Result.AdditionalUnconfirmed) == 0:
		c = *r.Result.Unconfirmed
	default:
		return false
	}
	return c.Name == r.HandoffTool && c.ID == r.Intent.CallID
}
