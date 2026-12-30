// Command tdagent serves the Agent Client Protocol over standard I/O.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/TokenDanceLab/agent-sdk-go/internal/acp"
	"github.com/TokenDanceLab/agent-sdk-go/providers"
)

func main() {
	if len(os.Args) < 2 || os.Args[1] != "acp" {
		fmt.Fprintln(os.Stderr, "usage: tdagent acp [--offline] [--session-dir PATH] [--allow-create] [--protocol responses|chat|messages]")
		if len(os.Args) == 2 && (os.Args[1] == "-h" || os.Args[1] == "--help") {
			return
		}
		os.Exit(2)
	}
	flags := flag.NewFlagSet("tdagent acp", flag.ExitOnError)
	offline := flags.Bool("offline", false, "use a scripted echo without network or tools")
	protocol := flags.String("protocol", "responses", "responses, chat, or messages")
	dir := flags.String("session-dir", "", "save completed conversations in a private absolute directory outside the project")
	create := flags.Bool("allow-create", false, "offer single-use approval for new Go files with a persistent session")
	flags.Parse(os.Args[2:])
	cfg := acp.Config{AllowCreate: *create, SessionDir: *dir, Offline: *offline, Protocol: providers.Protocol(*protocol)}
	switch cfg.Protocol {
	case providers.Responses, providers.ChatCompletions, providers.Messages:
	default:
		fmt.Fprintln(os.Stderr, "invalid protocol: expected responses, chat, or messages")
		os.Exit(2)
	}
	if flags.NArg() != 0 {
		flags.Usage()
		os.Exit(2)
	}
	if err := cfg.Serve(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
