package agents

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// Message is prior context selected by the host for a model decision.
// ID and Source are host metadata. The providers do not forward them.
// Role is "user", "assistant" or "tool".
type Message struct {
	ID, Role, Source string
	Content          []Block
}

// BlockKind identifies the payload of a Block.
type BlockKind string

const (
	TextBlock   BlockKind = "text"
	ImageBlock  BlockKind = "image"
	FileBlock   BlockKind = "file"
	CallBlock   BlockKind = "call"
	ResultBlock BlockKind = "result"
)

// Block carries text, an attachment reference, a prior call or its receipt.
// Images and files use exactly one HTTPS URL or FileID from the target
// provider. The provider can fetch a URL. The SDK never opens attachments.
// Name is a host label and MediaType is an optional format hint.
type Block struct {
	Kind                               BlockKind
	Text, URL, FileID, MediaType, Name string
	Call                               *Call
	Receipt                            *Receipt
}

var fileID = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func (b Block) validFor(role string) bool {
	switch b.Kind {
	case TextBlock:
		return (role == "user" || role == "assistant") && strings.TrimSpace(b.Text) != "" &&
			utf8.ValidString(b.Text) && b == (Block{Kind: TextBlock, Text: b.Text})
	case ImageBlock, FileBlock:
		if role != "user" || b.Text != "" || b.Call != nil || b.Receipt != nil {
			return false
		}
		if b.URL == "" {
			return fileID.MatchString(b.FileID)
		}
		u, err := url.Parse(b.URL)
		return b.FileID == "" && err == nil && u.Scheme == "https" && u.Hostname() != "" &&
			u.User == nil && utf8.ValidString(b.URL) && !strings.ContainsAny(b.URL, " \\")
	case CallBlock:
		c := b.Call
		return role == "assistant" && c != nil && strings.TrimSpace(c.ID) != "" && strings.TrimSpace(c.Name) != "" &&
			utf8.ValidString(c.ID) && utf8.ValidString(c.Name) && b == (Block{Kind: CallBlock, Call: c})
	case ResultBlock:
		return role == "tool" && b.Receipt != nil && validReceiptStatus(b.Receipt.Status) && b == (Block{Kind: ResultBlock, Receipt: b.Receipt})
	}
	return false
}

// ValidateMessages checks a self-contained projection. Users can supply
// text and attachments. Assistants can supply text and calls. Each call ID
// must be unique and matched by an exact receipt in the immediately following
// tool messages. Call.Input is host-defined. The HTTP providers require
// JSON objects and may further restrict attachment formats.
func ValidateMessages(messages []Message) error {
	seen := make(map[string]bool)
	pending := make(map[string]Call)
	for i, m := range messages {
		if len(m.Content) == 0 {
			return fmt.Errorf("agents: empty message %d", i)
		}
		if len(pending) > 0 && m.Role != "tool" {
			return fmt.Errorf("agents: missing tool result before message %d", i)
		}
		for j, b := range m.Content {
			if !b.validFor(m.Role) {
				return fmt.Errorf("agents: invalid role or block in message %d, block %d", i, j)
			}
			switch b.Kind {
			case CallBlock:
				if seen[b.Call.ID] {
					return fmt.Errorf("agents: duplicate call in message %d, block %d", i, j)
				}
				seen[b.Call.ID] = true
				pending[b.Call.ID] = *b.Call
			case ResultBlock:
				c := b.Receipt.Call
				if want, ok := pending[c.ID]; !ok || want != c {
					return fmt.Errorf("agents: unmatched receipt in message %d, block %d", i, j)
				}
				delete(pending, c.ID)
			}
		}
	}
	if len(pending) > 0 {
		return errors.New("agents: missing tool result at end of messages")
	}
	return nil
}

func cloneMessages(messages []Message) []Message {
	out := slices.Clone(messages)
	for i, m := range out {
		out[i].Content = slices.Clone(m.Content)
		for j := range out[i].Content {
			b := &out[i].Content[j]
			if b.Call != nil {
				b.Call = new(*b.Call)
			}
			if b.Receipt != nil {
				b.Receipt = new(*b.Receipt)
			}
		}
	}
	return out
}
