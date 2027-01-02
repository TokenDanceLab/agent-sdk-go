package agents

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"
)

// ToolError marks an executor failure that had no external effect and carries
// a model-safe message so the model can correct its call within the remaining
// budget. Hard stops (ErrDenied, ErrPaused, context cancellation) take
// precedence even when wrapped inside ToolError.
type ToolError struct {
	Message string // Safe to show to the model.
	Cause   error  // For the caller, never serialized.
}

func (e *ToolError) Error() string { return e.Message }
func (e *ToolError) Unwrap() error { return e.Cause }

// Recoverable wraps a model-safe correction hint for an executor failure that
// had no external effect. Cause is kept for Go callers via errors.Is and
// errors.As and is never persisted or sent to the model.
func Recoverable(message string, cause error) error {
	return &ToolError{Message: message, Cause: cause}
}

// ReceiptStatus classifies a recorded tool outcome.
type ReceiptStatus string

const (
	// ReceiptOK is the zero value for a confirmed successful tool call.
	ReceiptOK ReceiptStatus = ""
	// ReceiptError records a model-correctable tool failure with no external effect.
	ReceiptError ReceiptStatus = "error"
)

const (
	truncatedMarker = "\n...[truncated]"
	truncatedShort  = "...[truncated]"
)

func recoverableToolError(ctx context.Context, err error) (string, bool) {
	if err == nil {
		return "", false
	}
	// Refusals, pauses and cancellations always stop the run, even when wrapped.
	if ctx.Err() != nil ||
		errors.Is(err, ErrDenied) ||
		errors.Is(err, ErrPaused) ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) {
		return "", false
	}
	var te *ToolError
	if !errors.As(err, &te) || te == nil {
		return "", false
	}
	if strings.TrimSpace(te.Message) == "" || !utf8.ValidString(te.Message) {
		return "", false
	}
	return te.Message, true
}

// boundOutput returns a non-empty valid UTF-8 string of at most limit bytes
// when s exceeds limit, or an empty string when no truncation is needed.
func boundOutput(s string, limit int) string {
	if limit <= 0 || len(s) <= limit {
		return ""
	}
	if limit < len(truncatedMarker) {
		return truncatedShort[:limit]
	}
	budget := limit - len(truncatedMarker)
	end := 0
	for end < len(s) {
		_, size := utf8.DecodeRuneInString(s[end:])
		if end+size > budget {
			break
		}
		end += size
	}
	return s[:end] + truncatedMarker
}

func validReceiptStatus(status ReceiptStatus) bool {
	return status == ReceiptOK || status == ReceiptError
}

func validReceipts(receipts []Receipt) bool {
	for _, r := range receipts {
		if !validReceiptStatus(r.Status) {
			return false
		}
	}
	return true
}

func hasV4Receipts(receipts []Receipt) bool {
	for _, r := range receipts {
		if r.Status != ReceiptOK || r.ModelOutput != "" {
			return true
		}
	}
	return false
}
