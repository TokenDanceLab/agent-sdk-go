package agents

import (
	"net/url"
	"reflect"
	"strings"
	"testing"
)

func TestValidateMessages(t *testing.T) {
	first := Call{ID: "one", Name: "read", Input: "custom input"}
	second := Call{ID: "two", Name: "read", Input: "another input"}
	calls := Message{Role: "assistant", Content: []Block{
		{Kind: TextBlock, Text: "Checking."}, {Kind: CallBlock, Call: &first}, {Kind: CallBlock, Call: &second},
	}}
	result := func(c Call) Message {
		return Message{Role: "tool", Content: []Block{{Kind: ResultBlock, Receipt: &Receipt{Call: c}}}}
	}
	user := Message{Role: "user", Content: []Block{
		{Kind: TextBlock, Text: "Earlier question"},
		{Kind: ImageBlock, URL: "https://example.org/image?x=1&y=2"},
		{Kind: FileBlock, FileID: "file-123"},
	}}
	for _, messages := range [][]Message{nil, {user}, {user, calls, result(second), result(first), user}} {
		if err := ValidateMessages(messages); err != nil {
			t.Fatal(err)
		}
	}

	changed := first
	changed.Input = "other input"
	userCall := calls
	userCall.Role = "user"
	badResult := result(first)
	badResult.Content[0].Call = &first
	for name, messages := range map[string][]Message{
		"empty content":    {{Role: "user"}},
		"user call":        {userCall, result(first), result(second)},
		"mixed payloads":   {calls, badResult, result(second)},
		"orphan":           {result(first)},
		"missing result":   {calls, result(second)},
		"wrong call":       {calls, result(changed), result(second)},
		"interruption":     {calls, result(first), user, result(second)},
		"duplicate result": {calls, result(first), result(first), result(second)},
		"duplicate call":   {calls, result(first), result(second), calls, result(first), result(second)},
	} {
		t.Run(name, func(t *testing.T) {
			if ValidateMessages(messages) == nil {
				t.Fatal("accepted an incomplete or inconsistent projection")
			}
		})
	}
	for _, c := range []Call{{Name: "read"}, {ID: "one", Name: " "}} {
		m := Message{Role: "assistant", Content: []Block{{Kind: CallBlock, Call: &c}}}
		if ValidateMessages([]Message{m, result(c)}) == nil {
			t.Errorf("accepted unidentified call %+v", c)
		}
	}
}

func TestMessageRolesAndPayloads(t *testing.T) {
	text := Block{Kind: TextBlock, Text: "private"}
	for _, tc := range []struct {
		role string
		b    Block
	}{
		{"", text}, {"system", text}, {"developer", text}, {"tool", text},
		{"assistant", Block{Kind: ImageBlock, URL: "https://example.org/image"}},
		{"assistant", Block{Kind: FileBlock, FileID: "file-1"}},
		{"assistant", Block{Kind: "thinking", Text: "private"}},
		{"assistant", Block{Kind: CallBlock}},
		{"tool", Block{Kind: ResultBlock}},
		{"user", Block{Kind: TextBlock, Text: " \t"}},
		{"user", Block{Kind: TextBlock, Text: "\xff"}},
		{"user", Block{Kind: TextBlock, Text: "private", Call: &Call{}}},
		{"user", Block{Kind: TextBlock, Text: "private", URL: "https://example.org"}},
		{"user", Block{Kind: ImageBlock, Text: "private", URL: "https://example.org"}},
		{"user", Block{Kind: ImageBlock, URL: "data:image/png;base64,private"}},
		{"user", Block{Kind: ImageBlock, URL: "http://example.org"}},
		{"user", Block{Kind: ImageBlock, URL: "https:///private"}},
		{"user", Block{Kind: FileBlock, URL: (&url.URL{Scheme: "https", Host: "example.org", User: url.User("reader"), Path: "/doc"}).String()}},
		{"user", Block{Kind: FileBlock, URL: "file:///private"}},
		{"user", Block{Kind: FileBlock, FileID: "../private"}},
		{"user", Block{Kind: FileBlock, FileID: "file-1", URL: "https://example.org"}},
		{"user", Block{Kind: FileBlock}},
	} {
		m := Message{ID: "private", Role: tc.role, Source: "private", Content: []Block{tc.b}}
		if err := ValidateMessages([]Message{m}); err == nil || strings.Contains(err.Error(), "private") {
			t.Errorf("message %+v: %v", m, err)
		}
	}
}

func TestCloneMessages(t *testing.T) {
	c := Call{ID: "one", Name: "read", Input: "{}"}
	messages := []Message{
		{ID: "a", Source: "history", Role: "assistant", Content: []Block{{Kind: CallBlock, Call: &c}}},
		{Role: "tool", Content: []Block{{Kind: ResultBlock, Receipt: &Receipt{Call: c, Output: "done"}}}},
	}
	got := cloneMessages(messages)
	if !reflect.DeepEqual(got, messages) || cloneMessages(nil) != nil {
		t.Fatal("clone changed the messages")
	}
	got[0].ID = "other"
	got[0].Content[0].Kind = TextBlock
	got[0].Content[0].Call.Name = "write"
	got[1].Content[0].Receipt.Output = "changed"
	if messages[0].ID != "a" || messages[0].Content[0].Kind != CallBlock ||
		c.Name != "read" || messages[1].Content[0].Receipt.Output != "done" {
		t.Fatal("clone shares mutable state with the host")
	}
}
