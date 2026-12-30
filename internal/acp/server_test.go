package acp

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEOFWithBlockedOutput(t *testing.T) {
	in, client := io.Pipe()
	out, agent := io.Pipe()
	defer in.Close()
	defer client.Close()
	defer out.Close()
	defer agent.Close()
	done := make(chan error, 1)
	go func() { done <- (Config{Offline: true}).Serve(in, agent) }()

	// Read complete replies for setup, then exactly one byte of the update.
	// io.Pipe keeps the writer blocked until the whole frame is read.
	decoder := json.NewDecoder(out)
	var reply struct{ Result struct{ SessionID string } }
	for _, req := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`,
		fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":%q}}`, t.TempDir()),
	} {
		if _, err := fmt.Fprintln(client, req); err != nil {
			t.Fatal(err)
		}
		if err := decoder.Decode(&reply); err != nil {
			t.Fatal(err)
		}
	}
	id := reply.Result.SessionID
	if id == "" {
		t.Fatal("missing session ID")
	}
	fmt.Fprintf(client, `{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":"hello"}]}}`+"\n", id)
	if _, err := out.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(client, `{"jsonrpc":"2.0","method":"session/cancel","params":{"sessionId":%q}}`+"\n", id)
	client.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("EOF waited for a client that stopped reading")
	}
}

func TestSessionStorageIsOptIn(t *testing.T) {
	dir := t.TempDir()
	for _, path := range []string{".", filepath.Join(dir, "missing")} {
		if err := (Config{SessionDir: path}).Serve(strings.NewReader(""), io.Discard); err != errSessionDir {
			t.Fatalf("invalid directory accepted: %v", err)
		}
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatal(entries, err)
	}
}
