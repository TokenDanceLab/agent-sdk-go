package agents

import (
	"context"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"
)

// Exchange is the visible dialogue. Tool payloads stay in the original Entry.
type Exchange struct{ Question, Answer string }

// Conversation is the model-facing view of one branch before the current run.
type Conversation struct {
	Summary   string
	Exchanges []Exchange
}

func (c Conversation) clone() Conversation {
	c.Exchanges = slices.Clone(c.Exchanges)
	return c
}

// Bytes counts UTF-8 text in the history, excluding the current request and
// protocol overhead. Applications can apply their own tokenizer in Summarize.
func (c Conversation) Bytes() int {
	n := len(c.Summary)
	for _, turn := range c.Exchanges {
		n += len(turn.Question) + len(turn.Answer)
	}
	return n
}

// Summarizer receives the existing summary and the older complete turns.
// Return an error to leave the tree unchanged.
type Summarizer func(context.Context, Conversation) (string, error)

// Window limits projected history. Keep counts complete runs, including
// their follow-ups. A zero window turns off automatic compaction.
type Window struct {
	MaxBytes  int
	Keep      int
	Summarize Summarizer
}

var ErrWindow = errors.New("agents: history exceeds context window")

// SetWindow changes the policy for future turns. Policies are never persisted.
func (s *Session) SetWindow(w Window) error {
	if w.MaxBytes < 0 || w.Keep < 0 || w.MaxBytes > 0 && w.Summarize == nil {
		return ErrConfig
	}
	if err := s.lock(); err != nil {
		return err
	}
	defer s.writer.Unlock()
	s.window = w
	return nil
}

func (e Entry) appendTo(c *Conversation) {
	question, inputs := e.Prompt, e.Result.Inputs
	if tr := e.Result.lastTransfer(); tr != nil {
		question, inputs = tr.Prompt, inputs[tr.AfterInputs:]
	}
	for _, in := range inputs {
		if in.AfterAnswer != "" {
			c.Exchanges = append(c.Exchanges, Exchange{question, in.AfterAnswer})
			question = in.Text
		} else {
			question += "\nCorrection: " + in.Text
		}
	}
	c.Exchanges = append(c.Exchanges, Exchange{question, e.Result.Text})
}

// path follows parents, never physical insertion order. A compaction entry
// points to the last turn covered by its summary, preserving older branches.
func (s *Session) path() (string, []uint64) {
	var ids []uint64
	var through uint64
	var summary string
	for at := s.cursor.Head; at != 0 && at != through; {
		e := &s.entries[at-1]
		if e.Through == 0 {
			ids = append(ids, at)
			if len(e.Result.Transfers) > 0 {
				break
			}
		} else if through == 0 {
			through = e.Through
			summary = e.Summary
		}
		at = e.Parent
	}
	slices.Reverse(ids)
	return summary, ids
}

func (s *Session) project(summary string, ids []uint64) Conversation {
	c := Conversation{Summary: summary}
	for _, id := range ids {
		s.entries[id-1].appendTo(&c)
	}
	return c
}

// Context returns a snapshot. Switching to a parent restores that parent's view.
func (s *Session) Context() Conversation {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.project(s.path())
}

func (s *Session) fit(ctx context.Context) error {
	w := s.window
	if w.MaxBytes == 0 || s.Context().Bytes() <= w.MaxBytes {
		return nil
	}
	return s.compact(ctx, w)
}

// Compact replaces older turns in future model requests with a summary.
// The journal keeps the original turns. No model is called unless supplied.
func (s *Session) Compact(ctx context.Context, keep int, fn Summarizer) error {
	if keep < 0 || fn == nil {
		return ErrConfig
	}
	if err := s.lock(); err != nil {
		return err
	}
	defer s.writer.Unlock()
	if s.cursor.Run != nil {
		return ErrPending
	}
	return s.compact(ctx, Window{Keep: keep, Summarize: fn})
}

func (s *Session) compact(ctx context.Context, w Window) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	previous, ids := s.path()
	cut := len(ids) - w.Keep
	if cut <= 0 {
		if w.MaxBytes > 0 {
			return ErrWindow
		}
		return nil
	}
	if w.MaxBytes > 0 && s.project("", ids[cut:]).Bytes() >= w.MaxBytes {
		return ErrWindow
	}
	summary, err := w.Summarize(ctx, s.project(previous, ids[:cut]))
	if err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(summary) == "" || !utf8.ValidString(summary) {
		return ErrWindow
	}
	if w.MaxBytes > 0 && s.project(summary, ids[cut:]).Bytes() > w.MaxBytes {
		return ErrWindow
	}
	return s.commit(s.cursor.Head, nil, &Entry{Summary: summary, Through: ids[cut-1]})
}
