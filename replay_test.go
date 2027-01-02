package agents_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/TokenDanceLab/agent-sdk-go"
)

// These tests pin the stateless replay contract of Agent.RunWith. A host that
// never uses Session can keep its own ledger: it records model decisions and
// tool outcomes, then re-enters RunWith after a wake-up and replays them
// through Model and Execute. Nothing may survive in the SDK between runs.

var (
	errReplayTool             = errors.New("replay: tool failed")
	errReplayRecoverableCause = errors.New("replay: recoverable cause")
	errReplayModel            = errors.New("replay: model failed")
	errReplayHost             = errors.New("replay: host failed")
	errReplayLedgerMiss       = errors.New("replay: ledger miss")
)

type replayErrorSentinel struct {
	name string
	err  error
}

var replayErrorSentinels = []replayErrorSentinel{
	{"ErrConfig", agents.ErrConfig},
	{"ErrInvalidStep", agents.ErrInvalidStep},
	{"ErrDuplicateCall", agents.ErrDuplicateCall},
	{"ErrStepLimit", agents.ErrStepLimit},
	{"ErrCallLimit", agents.ErrCallLimit},
	{"ErrDenied", agents.ErrDenied},
	{"ErrPaused", agents.ErrPaused},
	{"ErrHostRequired", agents.ErrHostRequired},
	{"ErrInputConflict", agents.ErrInputConflict},
	{"ErrAfterCommit", agents.ErrAfterCommit},
	{"ErrNotSent", agents.ErrNotSent},
	{"ErrModelFailed", agents.ErrModelFailed},
	{"ErrModelUnresolved", agents.ErrModelUnresolved},
	{"ErrInvalidUsage", agents.ErrInvalidUsage},
	{"ErrModelClosed", agents.ErrModelClosed},
	{"ErrHook", agents.ErrHook},
	{"context.Canceled", context.Canceled},
	{"context.DeadlineExceeded", context.DeadlineExceeded},
	{"errReplayTool", errReplayTool},
	{"errReplayRecoverableCause", errReplayRecoverableCause},
	{"errReplayModel", errReplayModel},
	{"errReplayHost", errReplayHost},
	{"errReplayLedgerMiss", errReplayLedgerMiss},
}

func classifyReplayError(err error) string {
	if err == nil {
		return "nil"
	}
	var names []string
	for _, sentinel := range replayErrorSentinels {
		if errors.Is(err, sentinel.err) {
			names = append(names, sentinel.name)
		}
	}
	if len(names) == 0 {
		return "other:" + err.Error()
	}
	return strings.Join(names, "+")
}

type replayResultKind uint8

const (
	replayOK replayResultKind = iota
	replayRecoverable
	replayDenied
	replayError
)

func (k replayResultKind) String() string {
	switch k {
	case replayOK:
		return "ok"
	case replayRecoverable:
		return "recoverable"
	case replayDenied:
		return "denied"
	case replayError:
		return "error"
	default:
		return fmt.Sprintf("kind(%d)", uint8(k))
	}
}

type replayToolResult struct {
	Kind   replayResultKind
	Output string // Success output or safe recoverable message.
}

func (r replayToolResult) execute() (string, error) {
	switch r.Kind {
	case replayOK:
		return r.Output, nil
	case replayRecoverable:
		return "", agents.Recoverable(r.Output, errReplayRecoverableCause)
	case replayDenied:
		return "", agents.ErrDenied
	case replayError:
		return "", errReplayTool
	default:
		return "", fmt.Errorf("replay: unknown result kind %d", uint8(r.Kind))
	}
}

type replayCall struct {
	ID     string
	Name   string
	Input  string
	Result replayToolResult
}

type replayStep struct {
	Text  string
	Calls []replayCall
}

type replayScript struct {
	Prompt             string
	Steps              []replayStep
	MaxSteps           int
	MaxCalls           int
	MaxParallelReads   int
	ParallelReads      bool
	MaxToolOutputBytes int
	JitterSeed         int64
	Steers             []string
	FollowUps          []string
	// Before, when set, runs after the harness records Host.Before.
	Before func(context.Context, agents.Action) (*agents.Correction, error)
}

func (s replayScript) describe() string {
	var b strings.Builder
	fmt.Fprintf(&b, "prompt=%q maxSteps=%d maxCalls=%d parallel=%t maxParallelReads=%d maxOutput=%d seed=%d steers=%v followUps=%v steps=[",
		s.Prompt, s.MaxSteps, s.MaxCalls, s.ParallelReads, s.MaxParallelReads, s.MaxToolOutputBytes, s.JitterSeed, s.Steers, s.FollowUps)
	for i, step := range s.Steps {
		if i > 0 {
			b.WriteByte(' ')
		}
		fmt.Fprintf(&b, "%d:{text=%q calls=[", i+1, step.Text)
		for j, call := range step.Calls {
			if j > 0 {
				b.WriteByte(' ')
			}
			fmt.Fprintf(&b, "%s/%s/%q=>%s(%q)", call.ID, call.Name, call.Input, call.Result.Kind, call.Result.Output)
		}
		b.WriteString("]}")
	}
	b.WriteString("]")
	return b.String()
}

func (s replayScript) effectiveParallelReads() int {
	if !s.ParallelReads {
		return 0
	}
	if s.MaxParallelReads < 2 {
		return 2
	}
	return s.MaxParallelReads
}

func replayIsReadName(name string) bool {
	return name == "read" || name == "lookup"
}

func replayCallMap(s replayScript) map[string]replayToolResult {
	out := make(map[string]replayToolResult)
	for _, step := range s.Steps {
		for _, call := range step.Calls {
			out[call.ID] = call.Result
		}
	}
	return out
}

func cloneReplayStep(step agents.Step) agents.Step {
	step.Calls = slices.Clone(step.Calls)
	return step
}

func cloneReplaySteps(steps []agents.Step) []agents.Step {
	out := make([]agents.Step, len(steps))
	for i, step := range steps {
		out[i] = cloneReplayStep(step)
	}
	return out
}

func (s replayScript) decisionAt(step int) agents.Step {
	if step < 1 || step > len(s.Steps) {
		return agents.Step{Text: fmt.Sprintf("replay-final-%d", len(s.Steps))}
	}
	sp := s.Steps[step-1]
	if len(sp.Calls) == 0 {
		return agents.Step{Text: sp.Text}
	}
	out := agents.Step{Calls: make([]agents.Call, len(sp.Calls))}
	for i, call := range sp.Calls {
		out.Calls[i] = agents.Call{ID: call.ID, Name: call.Name, Input: call.Input}
	}
	return out
}

// replayLedger is what a host would persist between RunWith calls: the model
// decisions and the tool outcomes, keyed by call ID.
type replayLedger struct {
	Steps   []agents.Step
	Results map[string]replayToolResult
}

// replayRNG is a small fixed generator so seeded scripts and completion
// orders are stable across Go releases and platforms.
type replayRNG struct{ state uint64 }

func newReplayRNG(seed uint64) *replayRNG { return &replayRNG{state: seed} }

func (r *replayRNG) next() uint64 {
	r.state += 0x9e3779b97f4a7c15
	z := r.state
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}

func (r *replayRNG) intn(n int) int {
	if n <= 1 {
		return 0
	}
	return int(r.next() % uint64(n))
}

// replayGroupCompletionOrder returns a non-request permutation for a parallel
// group of at least two calls. A one-call group keeps its order.
func replayGroupCompletionOrder(ids []string, seed uint64, step, chunk int) []string {
	want := slices.Clone(ids)
	if len(want) < 2 {
		return want
	}
	rng := newReplayRNG(seed ^ uint64(step)*0x9e3779b97f4a7c15 ^ uint64(chunk+1)*0xbf58476d1ce4e5b9)
	offset := 1 + rng.intn(len(want)-1)
	out := make([]string, 0, len(want))
	out = append(out, want[offset:]...)
	out = append(out, want[:offset]...)
	for i := len(out) - 1; i > 0; i-- {
		j := rng.intn(i + 1)
		out[i], out[j] = out[j], out[i]
	}
	if slices.Equal(out, want) {
		out[0], out[1] = out[1], out[0]
	}
	return out
}

type replayGate struct {
	prev <-chan struct{}
	own  chan struct{}
}

// buildReplayGates mirrors Agent.groupSize so each parallel group executes
// concurrently and finishes in a seeded order.
func buildReplayGates(s replayScript) map[string]replayGate {
	gates := make(map[string]replayGate)
	width := s.effectiveParallelReads()
	for i, step := range s.Steps {
		calls := step.Calls
		if len(calls) == 0 {
			continue
		}
		groupWidth := 1
		if width >= 2 && len(calls) >= 2 {
			independent := true
			for _, call := range calls {
				if !replayIsReadName(call.Name) {
					independent = false
					break
				}
			}
			if independent {
				groupWidth = width
			}
		}
		chunk := 0
		for start := 0; start < len(calls); start += groupWidth {
			end := min(start+groupWidth, len(calls))
			group := calls[start:end]
			if len(group) > 1 {
				ids := make([]string, len(group))
				for j, call := range group {
					ids[j] = call.ID
				}
				order := replayGroupCompletionOrder(ids, uint64(s.JitterSeed), i+1, chunk)
				channels := make([]chan struct{}, len(order))
				for k := range channels {
					channels[k] = make(chan struct{})
				}
				for k, id := range order {
					var prev <-chan struct{}
					if k > 0 {
						prev = channels[k-1]
					}
					gates[id] = replayGate{prev: prev, own: channels[k]}
				}
			}
			chunk++
		}
	}
	return gates
}

func parseReplayAttemptID(id string) (runID string, step int, ok bool) {
	index := strings.LastIndex(id, ":model:")
	if index <= 0 {
		return "", 0, false
	}
	runID = id[:index]
	suffix := id[index+len(":model:"):]
	if suffix == "" {
		return runID, 0, false
	}
	for _, r := range suffix {
		if r < '0' || r > '9' {
			return runID, 0, false
		}
	}
	step, err := strconv.Atoi(suffix)
	if err != nil || step < 1 {
		return runID, 0, false
	}
	if fmt.Sprintf("%s:model:%d", runID, step) != id {
		return runID, 0, false
	}
	return runID, step, true
}

func mustReplayJSON(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("<json error: %v>", err)
	}
	return string(raw)
}

func normalizedReplayResultJSON(result agents.Result, runID string) string {
	if runID != "" {
		result.Attempts = slices.Clone(result.Attempts)
		for i := range result.Attempts {
			result.Attempts[i].ID = strings.ReplaceAll(result.Attempts[i].ID, runID, "<runID>")
		}
	}
	return mustReplayJSON(result)
}

type replayModelAttempt struct {
	RunID string
	ID    string
	CtxID string
	Step  int
}

type replayActionAttempt struct {
	RunID string
	ID    string
	Kind  agents.ActionKind
	Step  int
}

type replayStreamAttempt struct {
	RunID string
	ID    string
	Kind  agents.StreamKind
	Step  int
}

type replayReceiptView struct {
	Step   int
	CallID string
	Status agents.ReceiptStatus
	View   string
}

type replayExecutionRecord struct {
	Call   agents.Call
	Result replayToolResult
}

type replayCollector struct {
	script      replayScript
	ledger      *replayLedger
	callResults map[string]replayToolResult
	gates       map[string]replayGate

	mu sync.Mutex

	runID      string
	violations []string

	modelLines     []string
	hookModelLines []string
	beforeLines    []string
	execLines      []string
	hookToolLines  []string
	eventLines     []string
	streamLines    []string
	finishLines    []string

	outcome    agents.Outcome
	sawOutcome bool

	finishedOrder  []string
	modelAttempts  []replayModelAttempt
	actionAttempts []replayActionAttempt
	streamAttempts []replayStreamAttempt
	hookAttempts   []replayModelAttempt
	operationIDs   []string
	hookOperations []string
	hookCtxOps     []string
	receiptViews   []replayReceiptView
	events         []agents.Event

	decisions []agents.Step
	executed  []replayExecutionRecord
}

type replayRun struct {
	trace      replayTrace
	runID      string
	result     agents.Result
	err        error
	outcome    agents.Outcome
	violations []string

	finishedOrder  []string
	modelAttempts  []replayModelAttempt
	actionAttempts []replayActionAttempt
	streamAttempts []replayStreamAttempt
	hookAttempts   []replayModelAttempt
	operationIDs   []string
	hookOperations []string
	hookCtxOps     []string
	receiptViews   []replayReceiptView
	events         []agents.Event
	decisions      []agents.Step
	executed       []replayExecutionRecord
}

func (r replayRun) ledger() replayLedger {
	ledger := replayLedger{
		Steps:   cloneReplaySteps(r.decisions),
		Results: make(map[string]replayToolResult),
	}
	for _, item := range r.executed {
		ledger.Results[item.Call.ID] = item.Result
	}
	return ledger
}

func (c *replayCollector) violateLocked(format string, args ...any) {
	c.violations = append(c.violations, fmt.Sprintf(format, args...))
}

func (c *replayCollector) observeRunIDLocked(id string) {
	if id == "" {
		c.violateLocked("observed empty RunID")
		return
	}
	if c.runID == "" {
		c.runID = id
		return
	}
	if c.runID != id {
		c.violateLocked("RunID changed within one run: %q then %q", c.runID, id)
	}
}

func (c *replayCollector) model(ctx context.Context, turn agents.Turn) (agents.Step, error) {
	attemptID := agents.AttemptID(ctx)
	runID, step, ok := parseReplayAttemptID(attemptID)
	c.mu.Lock()
	if !ok {
		c.violateLocked("invalid AttemptID inside Model: %q", attemptID)
	} else {
		c.observeRunIDLocked(runID)
	}
	c.modelAttempts = append(c.modelAttempts, replayModelAttempt{RunID: runID, ID: attemptID, CtxID: attemptID, Step: step})
	if turn.Recovered {
		c.violateLocked("stateless Turn.Recovered is true at step %d", step)
	}
	for _, receipt := range turn.Receipts {
		c.receiptViews = append(c.receiptViews, replayReceiptView{
			Step: step, CallID: receipt.Call.ID, Status: receipt.Status, View: receipt.ModelView(),
		})
	}
	c.mu.Unlock()

	decision, err := c.decisionFor(step)
	line := fmt.Sprintf("model attempt=%s step=%d decision=%s turn=%s msgs=%d continuation=%t",
		attemptID, step, mustReplayJSON(decision), mustReplayJSON(turn), len(turn.Messages), turn.Continuation != nil)
	c.mu.Lock()
	c.modelLines = append(c.modelLines, line)
	c.decisions = append(c.decisions, cloneReplayStep(decision))
	c.mu.Unlock()
	return decision, err
}

func (c *replayCollector) decisionFor(step int) (agents.Step, error) {
	if c.ledger != nil {
		if step < 1 || step > len(c.ledger.Steps) {
			c.mu.Lock()
			c.violateLocked("ledger replay has no model decision for step %d", step)
			c.mu.Unlock()
			return agents.Step{}, fmt.Errorf("%w: model step %d", errReplayLedgerMiss, step)
		}
		return cloneReplayStep(c.ledger.Steps[step-1]), nil
	}
	return c.script.decisionAt(step), nil
}

func (c *replayCollector) execute(ctx context.Context, call agents.Call) (string, error) {
	opID := agents.OperationID(ctx)
	result, ok := c.callResults[call.ID]
	var out string
	var err error
	if ok {
		out, err = result.execute()
	} else {
		err = fmt.Errorf("%w: call %s", errReplayLedgerMiss, call.ID)
	}

	c.mu.Lock()
	c.operationIDs = append(c.operationIDs, opID)
	if opID != "" {
		c.violateLocked("stateless Execute observed OperationID %q for call %s", opID, call.ID)
	}
	if !ok {
		c.violateLocked("no recorded result for call %s", call.ID)
	} else {
		c.executed = append(c.executed, replayExecutionRecord{Call: call, Result: result})
	}
	c.execLines = append(c.execLines, fmt.Sprintf("exec call=%s name=%s input=%q op=%s out=%q err=%s result=%s missing=%t",
		call.ID, call.Name, call.Input, opID, out, classifyReplayError(err), result.Kind, !ok))
	c.mu.Unlock()

	if gate, gated := c.gates[call.ID]; gated {
		if gate.prev != nil {
			// A gate opens within microseconds. Bound the wait so a loop that
			// no longer runs the group concurrently fails instead of hanging.
			select {
			case <-gate.prev:
			case <-time.After(5 * time.Second):
				c.mu.Lock()
				c.violateLocked("gate before call %s never opened: the loop no longer runs this group concurrently", call.ID)
				c.mu.Unlock()
			}
		}
		c.mu.Lock()
		c.finishedOrder = append(c.finishedOrder, call.ID)
		c.mu.Unlock()
		close(gate.own)
	} else {
		c.mu.Lock()
		c.finishedOrder = append(c.finishedOrder, call.ID)
		c.mu.Unlock()
	}
	return out, err
}

func (c *replayCollector) recordBefore(action agents.Action) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.observeRunIDLocked(action.RunID)
	if parsedRun, parsedStep, ok := parseReplayAttemptID(action.AttemptID); !ok || parsedRun != action.RunID || parsedStep != action.Step {
		c.violateLocked("Host.Before AttemptID %q does not match run %q step %d", action.AttemptID, action.RunID, action.Step)
	}
	c.actionAttempts = append(c.actionAttempts, replayActionAttempt{RunID: action.RunID, ID: action.AttemptID, Kind: action.Kind, Step: action.Step})
	calls := make([]string, len(action.Calls))
	for i, call := range action.Calls {
		calls[i] = fmt.Sprintf("%s/%s/%q", call.ID, call.Name, call.Input)
	}
	line := fmt.Sprintf("before kind=%s step=%d run=%s attempt=%s target=%q answer=%q calls=[%s]",
		action.Kind, action.Step, action.RunID, action.AttemptID, action.Target, action.Answer, strings.Join(calls, " "))
	if action.Turn != nil {
		line += " turn=" + mustReplayJSON(*action.Turn)
	}
	c.beforeLines = append(c.beforeLines, line)
}

func (c *replayCollector) recordHookModel(ctx context.Context, call agents.ModelCall) {
	ctxAttempt := agents.AttemptID(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.observeRunIDLocked(call.RunID)
	if parsedRun, parsedStep, ok := parseReplayAttemptID(call.AttemptID); !ok || parsedRun != call.RunID || parsedStep != call.Step {
		c.violateLocked("ModelCall.AttemptID %q does not match run %q step %d", call.AttemptID, call.RunID, call.Step)
	}
	if ctxAttempt != call.AttemptID {
		c.violateLocked("ModelCall.AttemptID %q != AttemptID(ctx) %q", call.AttemptID, ctxAttempt)
	}
	c.hookAttempts = append(c.hookAttempts, replayModelAttempt{RunID: call.RunID, ID: call.AttemptID, CtxID: ctxAttempt, Step: call.Step})
	c.hookModelLines = append(c.hookModelLines, fmt.Sprintf("hook:model run=%s attempt=%s ctxAttempt=%s step=%d turn=%s",
		call.RunID, call.AttemptID, ctxAttempt, call.Step, mustReplayJSON(call.Turn)))
}

func (c *replayCollector) recordHookTool(ctx context.Context, call agents.ToolCall, out string, err error) {
	ctxOp := agents.OperationID(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.observeRunIDLocked(call.RunID)
	c.hookOperations = append(c.hookOperations, call.OperationID)
	c.hookCtxOps = append(c.hookCtxOps, ctxOp)
	if call.OperationID != "" {
		c.violateLocked("stateless ToolCall.OperationID is %q for call %s", call.OperationID, call.Call.ID)
	}
	if ctxOp != "" {
		c.violateLocked("stateless AroundTool observed OperationID %q for call %s", ctxOp, call.Call.ID)
	}
	if call.OperationID != ctxOp {
		c.violateLocked("ToolCall.OperationID %q != OperationID(ctx) %q", call.OperationID, ctxOp)
	}
	c.hookToolLines = append(c.hookToolLines, fmt.Sprintf("hook:tool call=%s name=%s input=%q step=%d op=%s ctxOp=%s out=%q err=%s",
		call.Call.ID, call.Call.Name, call.Call.Input, call.Step, call.OperationID, ctxOp, out, classifyReplayError(err)))
}

func (c *replayCollector) recordEvent(event agents.Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if event.Kind == agents.RunFinished {
		c.outcome = event.Outcome
		c.sawOutcome = true
	}
	c.events = append(c.events, event)
	c.eventLines = append(c.eventLines, fmt.Sprintf("event kind=%s step=%d call=%s tool=%s outcome=%s",
		event.Kind, event.Step, event.CallID, event.Tool, event.Outcome))
}

func (c *replayCollector) recordStream(event agents.StreamEvent) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.observeRunIDLocked(event.RunID)
	if parsedRun, parsedStep, ok := parseReplayAttemptID(event.AttemptID); !ok || parsedRun != event.RunID || parsedStep != event.Step {
		c.violateLocked("StreamEvent AttemptID %q does not match run %q step %d", event.AttemptID, event.RunID, event.Step)
	}
	c.streamAttempts = append(c.streamAttempts, replayStreamAttempt{RunID: event.RunID, ID: event.AttemptID, Kind: event.Kind, Step: event.Step})
	c.streamLines = append(c.streamLines, fmt.Sprintf("stream kind=%s run=%s attempt=%s step=%d text=%q",
		event.Kind, event.RunID, event.AttemptID, event.Step, event.Text))
	return nil
}

func (c *replayCollector) recordFinish(summary agents.RunSummary) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if summary.RunID == "" {
		c.violateLocked("OnRunFinish observed empty RunID")
	} else {
		c.observeRunIDLocked(summary.RunID)
	}
	c.finishLines = append(c.finishLines, fmt.Sprintf("finish run=%s result=%s err=%s",
		summary.RunID, normalizedReplayResultJSON(summary.Result, summary.RunID), classifyReplayError(summary.Err)))
}

func (c *replayCollector) result(result agents.Result, err error) replayRun {
	c.mu.Lock()
	defer c.mu.Unlock()

	runID := c.runID
	normalize := func(lines []string) []string {
		out := make([]string, len(lines))
		for i, line := range lines {
			if runID != "" {
				line = strings.ReplaceAll(line, runID, "<runID>")
			}
			out[i] = line
		}
		return out
	}

	if !c.sawOutcome {
		c.violateLocked("RunFinished event was not observed")
	}
	if runID != "" {
		if result.Steps != len(result.Attempts) {
			c.violateLocked("Result.Steps=%d but len(Result.Attempts)=%d", result.Steps, len(result.Attempts))
		}
		for i, attempt := range result.Attempts {
			wantStep := i + 1
			wantID := fmt.Sprintf("%s:model:%d", runID, wantStep)
			if attempt.Step != wantStep || attempt.ID != wantID {
				c.violateLocked("Result.Attempts[%d] = step %d id %q, want step %d id %q",
					i, attempt.Step, attempt.ID, wantStep, wantID)
			}
		}
	}
	unconfirmed := make(map[string]bool)
	if result.Unconfirmed != nil {
		unconfirmed[result.Unconfirmed.ID] = true
	}
	for _, call := range result.AdditionalUnconfirmed {
		unconfirmed[call.ID] = true
	}
	for _, receipt := range result.Receipts {
		if receipt.Status == agents.ReceiptError && unconfirmed[receipt.Call.ID] {
			c.violateLocked("recoverable receipt %s entered Unconfirmed", receipt.Call.ID)
		}
	}

	execLines := slices.Clone(c.execLines)
	slices.Sort(execLines)
	hookToolLines := slices.Clone(c.hookToolLines)
	slices.Sort(hookToolLines)

	var trace replayTrace
	trace = append(trace, normalize(c.modelLines)...)
	trace = append(trace, normalize(c.hookModelLines)...)
	trace = append(trace, normalize(c.beforeLines)...)
	trace = append(trace, normalize(execLines)...)
	trace = append(trace, normalize(hookToolLines)...)
	trace = append(trace, normalize(c.eventLines)...)
	trace = append(trace, normalize(c.streamLines)...)
	trace = append(trace, normalize(c.finishLines)...)
	trace = append(trace, "result="+normalizedReplayResultJSON(result, runID))
	trace = append(trace, "err="+classifyReplayError(err))
	trace = append(trace, "outcome="+string(c.outcome))

	return replayRun{
		trace:          trace,
		runID:          runID,
		result:         result,
		err:            err,
		outcome:        c.outcome,
		violations:     slices.Clone(c.violations),
		finishedOrder:  slices.Clone(c.finishedOrder),
		modelAttempts:  slices.Clone(c.modelAttempts),
		actionAttempts: slices.Clone(c.actionAttempts),
		streamAttempts: slices.Clone(c.streamAttempts),
		hookAttempts:   slices.Clone(c.hookAttempts),
		operationIDs:   slices.Clone(c.operationIDs),
		hookOperations: slices.Clone(c.hookOperations),
		hookCtxOps:     slices.Clone(c.hookCtxOps),
		receiptViews:   slices.Clone(c.receiptViews),
		events:         slices.Clone(c.events),
		decisions:      cloneReplaySteps(c.decisions),
		executed:       slices.Clone(c.executed),
	}
}

func executeStatelessReplay(script replayScript, ledger *replayLedger, withHooks bool) replayRun {
	collector := &replayCollector{
		script:      script,
		ledger:      ledger,
		callResults: replayCallMap(script),
		gates:       buildReplayGates(script),
	}
	if ledger != nil {
		collector.callResults = ledger.Results
	}

	var steer, followUp chan string
	if len(script.Steers) > 0 {
		steer = make(chan string, len(script.Steers))
		for _, text := range script.Steers {
			steer <- text
		}
	}
	if len(script.FollowUps) > 0 {
		followUp = make(chan string, len(script.FollowUps))
		for _, text := range script.FollowUps {
			followUp <- text
		}
	}

	host := &agents.Host{
		Before: func(ctx context.Context, action agents.Action) (*agents.Correction, error) {
			collector.recordBefore(action)
			if script.Before != nil {
				return script.Before(ctx, action)
			}
			return nil, nil
		},
		Stream: collector.recordStream,
	}
	var hooks *agents.Hooks
	if withHooks {
		hooks = &agents.Hooks{
			AroundModel: func(ctx context.Context, call agents.ModelCall, next func(context.Context) (agents.Step, error)) (agents.Step, error) {
				collector.recordHookModel(ctx, call)
				return next(ctx)
			},
			AroundTool: func(ctx context.Context, call agents.ToolCall, next func(context.Context) (string, error)) (string, error) {
				out, err := next(ctx)
				collector.recordHookTool(ctx, call, out, err)
				return out, err
			},
			OnRunFinish: func(_ context.Context, summary agents.RunSummary) {
				collector.recordFinish(summary)
			},
		}
	}

	agent := agents.Agent{
		Model:              collector.model,
		Execute:            collector.execute,
		MaxSteps:           script.MaxSteps,
		MaxCalls:           script.MaxCalls,
		MaxParallelReads:   script.effectiveParallelReads(),
		MaxToolOutputBytes: script.MaxToolOutputBytes,
	}
	if script.ParallelReads {
		agent.IsIndependentRead = func(call agents.Call) bool { return replayIsReadName(call.Name) }
	}

	controls := agents.Controls{
		Host:     host,
		Hooks:    hooks,
		Steer:    steer,
		FollowUp: followUp,
		OnEvent:  collector.recordEvent,
	}
	result, err := agent.RunWith(context.Background(), script.Prompt, controls)
	return collector.result(result, err)
}

type replayTrace []string

func replayTraceDiff(want, got replayTrace) string {
	n := min(len(want), len(got))
	for i := 0; i < n; i++ {
		if want[i] != got[i] {
			return fmt.Sprintf("line %d:\n  want: %s\n  got:  %s", i, want[i], got[i])
		}
	}
	if len(want) != len(got) {
		extra := want[n:]
		if len(got) > len(want) {
			extra = got[n:]
		}
		return fmt.Sprintf("line count %d vs %d; first extra: %s", len(want), len(got), extra[0])
	}
	return ""
}

func requireReplayClean(t *testing.T, label string, seed int64, script replayScript, run replayRun) {
	t.Helper()
	if len(run.violations) != 0 {
		t.Fatalf("%s: seed=%d stateless replay invariant violations: %v\nscript: %s", label, seed, run.violations, script.describe())
	}
}

func requireReplaySameTrace(t *testing.T, seed int64, script replayScript, want, got replayRun) {
	t.Helper()
	if diff := replayTraceDiff(want.trace, got.trace); diff != "" {
		t.Fatalf("seed=%d stateless replay trace mismatch: %s\nscript: %s", seed, diff, script.describe())
	}
}

func TestStatelessRunHasNoHiddenState(t *testing.T) {
	t.Run("repeat and interleave", func(t *testing.T) {
		scriptA := replayScript{
			Prompt:             "summarize inventory",
			MaxSteps:           4,
			MaxCalls:           6,
			ParallelReads:      true,
			MaxParallelReads:   3,
			MaxToolOutputBytes: 18,
			JitterSeed:         11,
			Steers:             []string{"prefer short answers"},
			FollowUps:          []string{"give the total"},
			Steps: []replayStep{
				{Calls: []replayCall{
					{ID: "a1", Name: "read", Input: `{"file":"a"}`, Result: replayToolResult{Kind: replayOK, Output: "alpha value with detail"}},
					{ID: "a2", Name: "read", Input: `{"file":"b"}`, Result: replayToolResult{Kind: replayRecoverable, Output: "pick another file from the listing"}},
					{ID: "a3", Name: "lookup", Input: `{"key":"c"}`, Result: replayToolResult{Kind: replayOK, Output: "gamma"}},
				}},
				{Calls: []replayCall{
					{ID: "a4", Name: "write", Input: `{"path":"out"}`, Result: replayToolResult{Kind: replayOK, Output: "saved"}},
				}},
				{Text: "inventory summarized"},
				{Text: "total is three"},
			},
		}
		scriptB := replayScript{
			Prompt:     "stop on denial",
			MaxSteps:   2,
			MaxCalls:   2,
			JitterSeed: 29,
			Steps: []replayStep{
				{Calls: []replayCall{
					{ID: "b1", Name: "read", Input: `{"file":"x"}`, Result: replayToolResult{Kind: replayOK, Output: "x"}},
					{ID: "b2", Name: "write", Input: `{"path":"y"}`, Result: replayToolResult{Kind: replayDenied}},
				}},
			},
		}

		aRun1 := executeStatelessReplay(scriptA, nil, true)
		bRun1 := executeStatelessReplay(scriptB, nil, true)
		aRun2 := executeStatelessReplay(scriptA, nil, true)
		bRun2 := executeStatelessReplay(scriptB, nil, true)

		for _, item := range []struct {
			label  string
			seed   int64
			script replayScript
			run    replayRun
		}{
			{"A first", 0, scriptA, aRun1},
			{"A repeat", 0, scriptA, aRun2},
			{"B first", 0, scriptB, bRun1},
			{"B repeat", 0, scriptB, bRun2},
		} {
			requireReplayClean(t, item.label, item.seed, item.script, item.run)
		}
		if aRun1.err != nil || aRun1.outcome != agents.Completed || aRun1.result.Text != "total is three" || len(aRun1.result.Inputs) != 2 {
			t.Fatalf("A result=%+v outcome=%s err=%v", aRun1.result, aRun1.outcome, aRun1.err)
		}
		if !errors.Is(bRun1.err, agents.ErrDenied) || bRun1.outcome != agents.Denied || len(bRun1.result.Receipts) != 1 {
			t.Fatalf("B result=%+v outcome=%s err=%v", bRun1.result, bRun1.outcome, bRun1.err)
		}
		if aRun1.runID == "" || bRun1.runID == "" || aRun1.runID == aRun2.runID || bRun1.runID == bRun2.runID {
			t.Fatalf("expected fresh RunIDs: A=%q/%q B=%q/%q", aRun1.runID, aRun2.runID, bRun1.runID, bRun2.runID)
		}
		requireReplaySameTrace(t, 0, scriptA, aRun1, aRun2)
		requireReplaySameTrace(t, 0, scriptB, bRun1, bRun2)
		if replayTraceDiff(aRun1.trace, bRun1.trace) == "" {
			t.Fatal("interleaved scripts A and B produced the same trace")
		}
		for _, run := range []replayRun{aRun1, aRun2, bRun1, bRun2} {
			if len(run.operationIDs) == 0 || len(run.hookOperations) == 0 || len(run.hookCtxOps) == 0 {
				t.Fatalf("expected to observe OperationID in stateless Execute and AroundTool: exec=%v hook=%v ctx=%v",
					run.operationIDs, run.hookOperations, run.hookCtxOps)
			}
			for _, op := range run.operationIDs {
				if op != "" {
					t.Fatalf("stateless OperationID(ctx)=%q", op)
				}
			}
		}
	})
}

func TestStatelessReplayDeterministic(t *testing.T) {
	t.Run("serial ledger replay", func(t *testing.T) {
		cases := []struct {
			name         string
			script       replayScript
			wantOutcome  agents.Outcome
			wantReceipts int
			wantErrors   []error
		}{
			{
				name:         "success after recoverable",
				wantOutcome:  agents.Completed,
				wantReceipts: 3,
				script: replayScript{
					Prompt:             "serial success",
					MaxSteps:           4,
					MaxCalls:           4,
					MaxToolOutputBytes: 20,
					Steps: []replayStep{
						{Calls: []replayCall{
							{ID: "c1", Name: "read", Input: `{"file":"a"}`, Result: replayToolResult{Kind: replayOK, Output: "first result"}},
							{ID: "c2", Name: "read", Input: `{"file":"b"}`, Result: replayToolResult{Kind: replayRecoverable, Output: "adjust the input and retry"}},
						}},
						{Calls: []replayCall{
							{ID: "c3", Name: "read", Input: `{"file":"c"}`, Result: replayToolResult{Kind: replayOK, Output: "second result"}},
						}},
						{Text: "all done"},
					},
				},
			},
			{
				name:         "denied stop",
				wantOutcome:  agents.Denied,
				wantReceipts: 1,
				wantErrors:   []error{agents.ErrDenied},
				script: replayScript{
					Prompt:   "denied stop",
					MaxSteps: 3,
					MaxCalls: 3,
					Steps: []replayStep{
						{Calls: []replayCall{
							{ID: "d1", Name: "write", Input: `{"path":"one"}`, Result: replayToolResult{Kind: replayOK, Output: "written"}},
							{ID: "d2", Name: "write", Input: `{"path":"two"}`, Result: replayToolResult{Kind: replayDenied}},
						}},
						{Text: "never"},
					},
				},
			},
			{
				name:         "tool failure",
				wantOutcome:  agents.Unconfirmed,
				wantReceipts: 1,
				wantErrors:   []error{errReplayTool},
				script: replayScript{
					Prompt:   "tool failure",
					MaxSteps: 3,
					MaxCalls: 3,
					Steps: []replayStep{
						{Calls: []replayCall{
							{ID: "e1", Name: "write", Input: `{"path":"one"}`, Result: replayToolResult{Kind: replayOK, Output: "stored"}},
							{ID: "e2", Name: "write", Input: `{"path":"two"}`, Result: replayToolResult{Kind: replayError}},
						}},
					},
				},
			},
			{
				name:         "step limit",
				wantOutcome:  agents.LimitReached,
				wantReceipts: 1,
				wantErrors:   []error{agents.ErrStepLimit, agents.ErrModelFailed},
				script: replayScript{
					Prompt:   "step limit",
					MaxSteps: 2,
					MaxCalls: 4,
					Steps: []replayStep{
						{Calls: []replayCall{
							{ID: "l1", Name: "read", Input: `{"file":"a"}`, Result: replayToolResult{Kind: replayOK, Output: "a"}},
						}},
						{Calls: []replayCall{
							{ID: "l2", Name: "read", Input: `{"file":"b"}`, Result: replayToolResult{Kind: replayOK, Output: "b"}},
						}},
					},
				},
			},
			{
				name:         "call limit",
				wantOutcome:  agents.LimitReached,
				wantReceipts: 0,
				wantErrors:   []error{agents.ErrCallLimit, agents.ErrModelFailed},
				script: replayScript{
					Prompt:   "call limit",
					MaxSteps: 3,
					MaxCalls: 1,
					Steps: []replayStep{
						{Calls: []replayCall{
							{ID: "k1", Name: "read", Input: `{"file":"a"}`, Result: replayToolResult{Kind: replayOK, Output: "a"}},
							{ID: "k2", Name: "read", Input: `{"file":"b"}`, Result: replayToolResult{Kind: replayOK, Output: "b"}},
						}},
					},
				},
			},
			{
				name:         "blank decision",
				wantOutcome:  agents.Failed,
				wantReceipts: 0,
				wantErrors:   []error{agents.ErrInvalidStep, agents.ErrModelFailed},
				script: replayScript{
					Prompt:   "blank decision",
					MaxSteps: 3,
					MaxCalls: 3,
					Steps: []replayStep{
						{Text: ""},
					},
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				first := executeStatelessReplay(tc.script, nil, true)
				requireReplayClean(t, "first", 0, tc.script, first)
				ledger := first.ledger()
				second := executeStatelessReplay(tc.script, &ledger, true)
				requireReplayClean(t, "replay", 0, tc.script, second)
				requireReplaySameTrace(t, 0, tc.script, first, second)
				if first.runID == second.runID {
					t.Fatalf("expected a fresh RunID on replay, both %q", first.runID)
				}
				for label, run := range map[string]replayRun{"first": first, "replay": second} {
					if run.outcome != tc.wantOutcome {
						t.Fatalf("%s outcome=%q want %q", label, run.outcome, tc.wantOutcome)
					}
					if len(run.result.Receipts) != tc.wantReceipts {
						t.Fatalf("%s receipts=%d want %d", label, len(run.result.Receipts), tc.wantReceipts)
					}
					if len(tc.wantErrors) == 0 {
						if run.err != nil {
							t.Fatalf("%s err=%v want nil", label, run.err)
						}
						continue
					}
					for _, wantErr := range tc.wantErrors {
						if !errors.Is(run.err, wantErr) {
							t.Fatalf("%s err=%v want errors.Is(%v)", label, run.err, wantErr)
						}
					}
				}
			})
		}
	})

	t.Run("parallel reads", func(t *testing.T) {
		seed := int64(41)
		ids := []string{"p1", "p2", "p3", "p4"}
		script := replayScript{
			Prompt:             "read four",
			MaxSteps:           3,
			MaxCalls:           8,
			ParallelReads:      true,
			MaxParallelReads:   4,
			MaxToolOutputBytes: 24,
			JitterSeed:         seed,
			Steps: []replayStep{
				{Calls: []replayCall{
					{ID: "p1", Name: "read", Input: `{"file":"one"}`, Result: replayToolResult{Kind: replayOK, Output: "one"}},
					{ID: "p2", Name: "read", Input: `{"file":"two"}`, Result: replayToolResult{Kind: replayRecoverable, Output: "two missing, pick another"}},
					{ID: "p3", Name: "lookup", Input: `{"key":"three"}`, Result: replayToolResult{Kind: replayOK, Output: "three"}},
					{ID: "p4", Name: "read", Input: `{"file":"four"}`, Result: replayToolResult{Kind: replayOK, Output: "four"}},
				}},
				{Text: "parallel reads complete"},
			},
		}
		first := executeStatelessReplay(script, nil, true)
		requireReplayClean(t, "first", seed, script, first)
		ledger := first.ledger()
		second := executeStatelessReplay(script, &ledger, true)
		requireReplayClean(t, "replay", seed, script, second)
		requireReplaySameTrace(t, seed, script, first, second)

		wantFinish := replayGroupCompletionOrder(ids, uint64(seed), 1, 0)
		if slices.Equal(wantFinish, ids) {
			t.Fatalf("seed %d must complete in a non-request order", seed)
		}
		if err := first.err; err != nil || first.outcome != agents.Completed || first.result.Text != "parallel reads complete" {
			t.Fatalf("result=%+v outcome=%s err=%v", first.result, first.outcome, first.err)
		}
		wantStatus := []agents.ReceiptStatus{agents.ReceiptOK, agents.ReceiptError, agents.ReceiptOK, agents.ReceiptOK}
		for i, id := range ids {
			if first.result.Receipts[i].Call.ID != id || first.result.Receipts[i].Status != wantStatus[i] {
				t.Fatalf("receipt %d = %+v, want call %s status %q", i, first.result.Receipts[i], id, wantStatus[i])
			}
			if first.result.Receipts[i] != second.result.Receipts[i] {
				t.Fatalf("receipt %d differs across replay: %+v vs %+v", i, first.result.Receipts[i], second.result.Receipts[i])
			}
		}
		wantEvents := []string{
			"model_started::",
			"tool_requested:p1:",
			"tool_requested:p2:",
			"tool_requested:p3:",
			"tool_requested:p4:",
			"tool_confirmed:p1:",
			"tool_errored:p2:",
			"tool_confirmed:p3:",
			"tool_confirmed:p4:",
			"model_started::",
			"answered::",
			"run_finished::completed",
		}
		if got := replayEventLabels(first.events); !slices.Equal(got, wantEvents) {
			t.Fatalf("events=%v want=%v", got, wantEvents)
		}
		if !slices.Equal(first.finishedOrder, wantFinish) || !slices.Equal(second.finishedOrder, wantFinish) {
			t.Fatalf("finished order=%v/%v want=%v", first.finishedOrder, second.finishedOrder, wantFinish)
		}
	})

	t.Run("host pause", func(t *testing.T) {
		script := replayScript{
			Prompt:   "pause after tool",
			MaxSteps: 4,
			MaxCalls: 4,
			Steps: []replayStep{
				{Calls: []replayCall{
					{ID: "h1", Name: "read", Input: `{"file":"x"}`, Result: replayToolResult{Kind: replayOK, Output: "x"}},
				}},
				{Text: "never reached"},
			},
			Before: func(_ context.Context, action agents.Action) (*agents.Correction, error) {
				if action.Kind == agents.BeforeModel && action.Step == 2 {
					return nil, agents.ErrPaused
				}
				return nil, nil
			},
		}
		first := executeStatelessReplay(script, nil, true)
		requireReplayClean(t, "first", 0, script, first)
		ledger := first.ledger()
		second := executeStatelessReplay(script, &ledger, true)
		requireReplayClean(t, "replay", 0, script, second)
		requireReplaySameTrace(t, 0, script, first, second)
		if !errors.Is(first.err, agents.ErrPaused) || first.outcome != agents.Paused || len(first.result.Receipts) != 1 {
			t.Fatalf("result=%+v outcome=%s err=%v", first.result, first.outcome, first.err)
		}
		wantKinds := []agents.ActionKind{agents.BeforeModel, agents.BeforeTools, agents.BeforeModel}
		if got := replayActionKinds(first.actionAttempts); !slices.Equal(got, wantKinds) {
			t.Fatalf("Host.Before kinds=%v want=%v", got, wantKinds)
		}
	})

	t.Run("host correction", func(t *testing.T) {
		script := replayScript{
			Prompt:   "correct me",
			MaxSteps: 3,
			MaxCalls: 4,
			Steps: []replayStep{
				{Calls: []replayCall{
					{ID: "s1", Name: "read", Input: `{"file":"stale"}`, Result: replayToolResult{Kind: replayOK, Output: "stale"}},
					{ID: "s2", Name: "write", Input: `{"path":"stale"}`, Result: replayToolResult{Kind: replayOK, Output: "also stale"}},
				}},
				{Text: "answered after correction"},
			},
			Before: func(_ context.Context, action agents.Action) (*agents.Correction, error) {
				if action.Kind == agents.BeforeTools && action.Step == 1 && len(action.Calls) == 1 && action.Calls[0].ID == "s1" {
					return &agents.Correction{ID: "corr-1", Text: "answer now"}, nil
				}
				return nil, nil
			},
		}
		first := executeStatelessReplay(script, nil, true)
		requireReplayClean(t, "first", 0, script, first)
		ledger := first.ledger()
		second := executeStatelessReplay(script, &ledger, true)
		requireReplayClean(t, "replay", 0, script, second)
		requireReplaySameTrace(t, 0, script, first, second)
		if first.err != nil || first.outcome != agents.Completed || first.result.Text != "answered after correction" ||
			len(first.result.Receipts) != 0 || len(first.result.Inputs) != 1 || first.result.Inputs[0].ID != "corr-1" {
			t.Fatalf("result=%+v outcome=%s err=%v", first.result, first.outcome, first.err)
		}
		wantKinds := []agents.ActionKind{agents.BeforeModel, agents.BeforeTools, agents.BeforeModel, agents.BeforeCommit}
		if got := replayActionKinds(first.actionAttempts); !slices.Equal(got, wantKinds) {
			t.Fatalf("Host.Before kinds=%v want=%v", got, wantKinds)
		}
	})
}

func replayEventLabels(events []agents.Event) []string {
	out := make([]string, len(events))
	for i, event := range events {
		out[i] = fmt.Sprintf("%s:%s:%s", event.Kind, event.CallID, event.Outcome)
	}
	return out
}

func replayActionKinds(actions []replayActionAttempt) []agents.ActionKind {
	out := make([]agents.ActionKind, len(actions))
	for i, action := range actions {
		out[i] = action.Kind
	}
	return out
}

func TestStatelessRecoverableReplay(t *testing.T) {
	t.Run("correction then success", func(t *testing.T) {
		const limit = 18
		message := "choose an existing file from the listing"
		script := replayScript{
			Prompt:             "recover from bad file",
			MaxSteps:           4,
			MaxCalls:           4,
			MaxToolOutputBytes: limit,
			Steps: []replayStep{
				{Calls: []replayCall{
					{ID: "c1", Name: "read", Input: `{"file":"typo"}`, Result: replayToolResult{Kind: replayRecoverable, Output: message}},
				}},
				{Calls: []replayCall{
					{ID: "c2", Name: "read", Input: `{"file":"real"}`, Result: replayToolResult{Kind: replayOK, Output: "found content"}},
				}},
				{Text: "done: found content"},
			},
		}
		first := executeStatelessReplay(script, nil, true)
		requireReplayClean(t, "first", 0, script, first)
		ledger := first.ledger()
		second := executeStatelessReplay(script, &ledger, true)
		requireReplayClean(t, "replay", 0, script, second)
		requireReplaySameTrace(t, 0, script, first, second)

		for label, run := range map[string]replayRun{"first": first, "replay": second} {
			if run.err != nil || run.result.Text != "done: found content" || len(run.result.Receipts) != 2 {
				t.Fatalf("%s result=%+v err=%v", label, run.result, run.err)
			}
			if run.result.Unconfirmed != nil || len(run.result.AdditionalUnconfirmed) != 0 {
				t.Fatalf("%s recoverable error entered Unconfirmed: %+v", label, run.result)
			}
			recoverable := run.result.Receipts[0]
			if recoverable.Status != agents.ReceiptError || recoverable.Output != message {
				t.Fatalf("%s recoverable receipt=%+v", label, recoverable)
			}
			view := recoverable.ModelView()
			if view == "" || view == message || !utf8.ValidString(view) || len(view) > limit {
				t.Fatalf("%s bounded ModelView=%q len=%d", label, view, len(view))
			}
			if run.result.Receipts[1].Status != agents.ReceiptOK || run.result.Receipts[1].Output != "found content" {
				t.Fatalf("%s second receipt=%+v", label, run.result.Receipts[1])
			}
		}
		if first.result.Receipts[0].ModelView() != second.result.Receipts[0].ModelView() {
			t.Fatalf("replayed ModelView changed: %q vs %q",
				first.result.Receipts[0].ModelView(), second.result.Receipts[0].ModelView())
		}
		if !slices.Equal(first.receiptViews, second.receiptViews) {
			t.Fatalf("model receipt views changed across replay: %+v vs %+v", first.receiptViews, second.receiptViews)
		}
		var sawReplayedView bool
		for _, view := range second.receiptViews {
			if view.Step == 2 && view.CallID == "c1" {
				sawReplayedView = true
				if view.Status != agents.ReceiptError || view.View != first.result.Receipts[0].ModelView() {
					t.Fatalf("replayed turn receipt view=%+v want status error view %q", view, first.result.Receipts[0].ModelView())
				}
			}
		}
		if !sawReplayedView {
			t.Fatalf("model never observed replayed recoverable receipt: %+v", second.receiptViews)
		}
	})

	t.Run("mixed parallel stop", func(t *testing.T) {
		seed := int64(77)
		const limit = 16
		message := "retry m2 with a valid path"
		ids := []string{"m1", "m2", "m3", "m4"}
		script := replayScript{
			Prompt:             "mixed reads",
			MaxSteps:           3,
			MaxCalls:           6,
			ParallelReads:      true,
			MaxParallelReads:   4,
			MaxToolOutputBytes: limit,
			JitterSeed:         seed,
			Steps: []replayStep{
				{Calls: []replayCall{
					{ID: "m1", Name: "read", Input: `{"file":"one"}`, Result: replayToolResult{Kind: replayOK, Output: "ok-one"}},
					{ID: "m2", Name: "read", Input: `{"file":"two"}`, Result: replayToolResult{Kind: replayRecoverable, Output: message}},
					{ID: "m3", Name: "read", Input: `{"file":"three"}`, Result: replayToolResult{Kind: replayDenied}},
					{ID: "m4", Name: "read", Input: `{"file":"four"}`, Result: replayToolResult{Kind: replayError}},
				}},
				{Text: "never reached"},
			},
		}
		first := executeStatelessReplay(script, nil, true)
		requireReplayClean(t, "first", seed, script, first)
		ledger := first.ledger()
		second := executeStatelessReplay(script, &ledger, true)
		requireReplayClean(t, "replay", seed, script, second)
		requireReplaySameTrace(t, seed, script, first, second)

		for label, run := range map[string]replayRun{"first": first, "replay": second} {
			if !errors.Is(run.err, agents.ErrDenied) || !errors.Is(run.err, errReplayTool) {
				t.Fatalf("%s err=%v want ErrDenied and errReplayTool", label, run.err)
			}
			if errors.Is(run.err, agents.ErrPaused) || errors.Is(run.err, errReplayRecoverableCause) {
				t.Fatalf("%s err=%v must not match hard stop or recoverable cause", label, run.err)
			}
			if run.outcome != agents.Unconfirmed || run.result.Unconfirmed == nil || run.result.Unconfirmed.ID != "m4" || len(run.result.AdditionalUnconfirmed) != 0 {
				t.Fatalf("%s result=%+v outcome=%s err=%v", label, run.result, run.outcome, run.err)
			}
			if len(run.result.Receipts) != 2 ||
				run.result.Receipts[0].Call.ID != "m1" || run.result.Receipts[0].Status != agents.ReceiptOK || run.result.Receipts[0].Output != "ok-one" ||
				run.result.Receipts[1].Call.ID != "m2" || run.result.Receipts[1].Status != agents.ReceiptError || run.result.Receipts[1].Output != message {
				t.Fatalf("%s receipts=%+v", label, run.result.Receipts)
			}
			view := run.result.Receipts[1].ModelView()
			if view == "" || !utf8.ValidString(view) || len(view) > limit {
				t.Fatalf("%s bounded recoverable ModelView=%q len=%d", label, view, len(view))
			}
			if run.result.Unconfirmed.ID == "m2" || run.result.Unconfirmed.ID == "m3" || run.result.Unconfirmed.ID == "m1" {
				t.Fatalf("%s wrong Unconfirmed %+v", label, run.result.Unconfirmed)
			}
		}
		if first.result.Receipts[1].ModelView() != second.result.Receipts[1].ModelView() {
			t.Fatalf("replayed ModelView changed: %q vs %q",
				first.result.Receipts[1].ModelView(), second.result.Receipts[1].ModelView())
		}
		wantEvents := []string{
			"model_started::",
			"tool_requested:m1:",
			"tool_requested:m2:",
			"tool_requested:m3:",
			"tool_requested:m4:",
			"tool_confirmed:m1:",
			"tool_errored:m2:",
			"tool_denied:m3:",
			"tool_unconfirmed:m4:",
			"run_finished::unconfirmed",
		}
		if got := replayEventLabels(first.events); !slices.Equal(got, wantEvents) {
			t.Fatalf("events=%v want=%v", got, wantEvents)
		}
		wantFinish := replayGroupCompletionOrder(ids, uint64(seed), 1, 0)
		if slices.Equal(wantFinish, ids) || !slices.Equal(first.finishedOrder, wantFinish) || !slices.Equal(second.finishedOrder, wantFinish) {
			t.Fatalf("finished order=%v/%v want=%v (request=%v)", first.finishedOrder, second.finishedOrder, wantFinish, ids)
		}
	})
}

func TestStatelessAttemptIDStable(t *testing.T) {
	script := replayScript{
		Prompt:   "attempt ids",
		MaxSteps: 4,
		MaxCalls: 6,
		Steps: []replayStep{
			{Calls: []replayCall{
				{ID: "t1", Name: "read", Input: `{"file":"one"}`, Result: replayToolResult{Kind: replayOK, Output: "one"}},
				{ID: "t2", Name: "read", Input: `{"file":"two"}`, Result: replayToolResult{Kind: replayOK, Output: "two"}},
			}},
			{Calls: []replayCall{
				{ID: "t3", Name: "read", Input: `{"file":"three"}`, Result: replayToolResult{Kind: replayOK, Output: "three"}},
			}},
			{Text: "finished"},
		},
	}
	first := executeStatelessReplay(script, nil, true)
	requireReplayClean(t, "first", 0, script, first)
	ledger := first.ledger()
	second := executeStatelessReplay(script, &ledger, true)
	requireReplayClean(t, "replay", 0, script, second)

	for label, run := range map[string]replayRun{"first": first, "replay": second} {
		if run.runID == "" || run.err != nil || run.result.Steps != 3 {
			t.Fatalf("%s runID=%q steps=%d err=%v", label, run.runID, run.result.Steps, run.err)
		}
		if len(run.modelAttempts) != 3 || len(run.hookAttempts) != 3 || len(run.result.Attempts) != 3 {
			t.Fatalf("%s attempts model=%d hook=%d result=%d", label, len(run.modelAttempts), len(run.hookAttempts), len(run.result.Attempts))
		}
		byStep := make(map[int]string)
		for i, attempt := range run.modelAttempts {
			step := i + 1
			want := fmt.Sprintf("%s:model:%d", run.runID, step)
			if attempt.Step != step || attempt.ID != want || attempt.CtxID != want {
				t.Fatalf("%s Model attempt[%d]=%+v want step %d id %q", label, i, attempt, step, want)
			}
			byStep[step] = want
		}
		for i, attempt := range run.hookAttempts {
			step := i + 1
			want := byStep[step]
			if attempt.Step != step || attempt.RunID != run.runID || attempt.ID != want || attempt.CtxID != want {
				t.Fatalf("%s ModelCall attempt[%d]=%+v want id %q ctx %q", label, i, attempt, want, want)
			}
		}
		if len(run.actionAttempts) != 7 {
			t.Fatalf("%s Host.Before actions=%d want 7", label, len(run.actionAttempts))
		}
		actionKinds := map[int][]agents.ActionKind{}
		for _, action := range run.actionAttempts {
			want, ok := byStep[action.Step]
			if !ok || action.RunID != run.runID || action.ID != want {
				t.Fatalf("%s Action %+v does not match ModelCall AttemptID %q", label, action, want)
			}
			actionKinds[action.Step] = append(actionKinds[action.Step], action.Kind)
		}
		if !slices.Equal(actionKinds[1], []agents.ActionKind{agents.BeforeModel, agents.BeforeTools, agents.BeforeTools}) ||
			!slices.Equal(actionKinds[2], []agents.ActionKind{agents.BeforeModel, agents.BeforeTools}) ||
			!slices.Equal(actionKinds[3], []agents.ActionKind{agents.BeforeModel, agents.BeforeCommit}) ||
			len(actionKinds[4]) != 0 {
			t.Fatalf("%s action kinds by step=%v", label, actionKinds)
		}
		if len(run.streamAttempts) != 4 {
			t.Fatalf("%s stream attempts=%d want 4", label, len(run.streamAttempts))
		}
		for _, stream := range run.streamAttempts {
			want, ok := byStep[stream.Step]
			if !ok || stream.RunID != run.runID || stream.ID != want {
				t.Fatalf("%s Stream %+v does not match AttemptID %q", label, stream, want)
			}
		}
		for i, attempt := range run.result.Attempts {
			step := i + 1
			want := byStep[step]
			if attempt.ID != want || attempt.Step != step || attempt.Status != agents.ModelConfirmed {
				t.Fatalf("%s Result.Attempts[%d]=%+v want id %q", label, i, attempt, want)
			}
		}
	}

	wantSuffixes := []string{":model:1", ":model:2", ":model:3"}
	wantStreams := []string{":model:1", ":model:2", ":model:3", ":model:3"}
	wantActions := []string{":model:1", ":model:1", ":model:1", ":model:2", ":model:2", ":model:3", ":model:3"}
	if first.runID == second.runID {
		t.Fatalf("expected a fresh RunID on re-entry, both %q", first.runID)
	}
	for _, run := range []replayRun{first, second} {
		label := "first"
		if run.runID == second.runID {
			label = "replay"
		}
		if got := replayModelSuffixes(run.modelAttempts, run.runID); !slices.Equal(got, wantSuffixes) {
			t.Fatalf("%s Model AttemptID suffixes=%v want=%v", label, got, wantSuffixes)
		}
		if got := replayModelSuffixes(run.hookAttempts, run.runID); !slices.Equal(got, wantSuffixes) {
			t.Fatalf("%s ModelCall AttemptID suffixes=%v want=%v", label, got, wantSuffixes)
		}
		if got := replayStreamSuffixes(run); !slices.Equal(got, wantStreams) {
			t.Fatalf("%s StreamEvent AttemptID suffixes=%v want=%v", label, got, wantStreams)
		}
		if got := replayActionSuffixes(run); !slices.Equal(got, wantActions) {
			t.Fatalf("%s Action AttemptID suffixes=%v want=%v", label, got, wantActions)
		}
	}
}

func replayModelSuffixes(attempts []replayModelAttempt, runID string) []string {
	out := make([]string, len(attempts))
	for i, attempt := range attempts {
		out[i] = strings.TrimPrefix(attempt.ID, runID)
	}
	return out
}

func replayStreamSuffixes(run replayRun) []string {
	out := make([]string, len(run.streamAttempts))
	for i, attempt := range run.streamAttempts {
		out[i] = strings.TrimPrefix(attempt.ID, run.runID)
	}
	return out
}

func replayActionSuffixes(run replayRun) []string {
	out := make([]string, len(run.actionAttempts))
	for i, attempt := range run.actionAttempts {
		out[i] = strings.TrimPrefix(attempt.ID, run.runID)
	}
	return out
}

func TestStatelessReplayProperty(t *testing.T) {
	seeds := make([]int64, 200)
	for i := range seeds {
		seeds[i] = int64(i*7919 + 17)
	}
	for _, seed := range seeds {
		seed := seed
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			script := replayPropertyScript(seed)
			withHooks := seed%2 == 0
			first := executeStatelessReplay(script, nil, withHooks)
			requireReplayClean(t, "first", seed, script, first)
			ledger := first.ledger()
			second := executeStatelessReplay(script, &ledger, withHooks)
			requireReplayClean(t, "ledger replay", seed, script, second)
			requireReplaySameTrace(t, seed, script, first, second)
			requireReplayRecoverableReceipts(t, seed, script, first)
			requireReplayRecoverableReceipts(t, seed, script, second)
		})
	}
}

func replayPropertyScript(seed int64) replayScript {
	rng := newReplayRNG(uint64(seed))
	script := replayScript{
		Prompt:     fmt.Sprintf("property prompt %d", seed),
		JitterSeed: seed,
	}
	script.MaxSteps = 1 + rng.intn(5)
	script.MaxCalls = 1 + rng.intn(6)
	script.ParallelReads = rng.intn(2) == 0
	if script.ParallelReads {
		script.MaxParallelReads = 2 + rng.intn(3)
	}
	switch rng.intn(4) {
	case 0:
		script.MaxToolOutputBytes = 0
	case 1:
		script.MaxToolOutputBytes = 8
	case 2:
		script.MaxToolOutputBytes = 16
	case 3:
		script.MaxToolOutputBytes = 32
	}
	stepCount := 1 + rng.intn(6)
	for i := 0; i < stepCount; i++ {
		var step replayStep
		callCount := rng.intn(4)
		if callCount == 0 {
			if rng.intn(8) == 0 {
				step.Text = ""
			} else {
				step.Text = fmt.Sprintf("answer-%d-%d", seed, i+1)
			}
		} else {
			for j := 0; j < callCount; j++ {
				id := fmt.Sprintf("s%dc%d", i+1, j+1)
				name := replayPropertyCallName(rng, script.ParallelReads)
				input := fmt.Sprintf(`{"id":%q,"n":%d}`, id, rng.intn(4))
				step.Calls = append(step.Calls, replayCall{
					ID: id, Name: name, Input: input, Result: replayPropertyResult(rng, id),
				})
			}
		}
		script.Steps = append(script.Steps, step)
	}
	return script
}

func replayPropertyCallName(rng *replayRNG, parallel bool) string {
	if parallel {
		if rng.intn(2) == 0 {
			return "read"
		}
		return "lookup"
	}
	switch rng.intn(3) {
	case 0:
		return "read"
	case 1:
		return "lookup"
	default:
		return "write"
	}
}

func replayPropertyResult(rng *replayRNG, id string) replayToolResult {
	roll := rng.intn(100)
	switch {
	case roll < 55:
		return replayToolResult{Kind: replayOK, Output: replayPropertyText(rng, "ok-"+id)}
	case roll < 75:
		return replayToolResult{Kind: replayRecoverable, Output: replayPropertyText(rng, "retry-"+id)}
	case roll < 87:
		return replayToolResult{Kind: replayDenied}
	default:
		return replayToolResult{Kind: replayError}
	}
}

func replayPropertyText(rng *replayRNG, prefix string) string {
	return prefix + "-" + strings.Repeat("x", 1+rng.intn(40))
}

func requireReplayRecoverableReceipts(t *testing.T, seed int64, script replayScript, run replayRun) {
	t.Helper()
	unconfirmed := make(map[string]bool)
	if run.result.Unconfirmed != nil {
		unconfirmed[run.result.Unconfirmed.ID] = true
	}
	for _, call := range run.result.AdditionalUnconfirmed {
		unconfirmed[call.ID] = true
	}
	for _, receipt := range run.result.Receipts {
		if receipt.Status != agents.ReceiptError {
			continue
		}
		if unconfirmed[receipt.Call.ID] {
			t.Fatalf("seed=%d recoverable receipt %s entered Unconfirmed\nscript: %s", seed, receipt.Call.ID, script.describe())
		}
		if view := receipt.ModelView(); view == "" || !utf8.ValidString(view) {
			t.Fatalf("seed=%d recoverable receipt %s has invalid ModelView %q\nscript: %s", seed, receipt.Call.ID, view, script.describe())
		}
	}
}
