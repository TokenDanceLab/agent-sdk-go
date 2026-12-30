package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/TokenDanceLab/agent-sdk-go/internal/gotools"
	"github.com/TokenDanceLab/agent-sdk-go/providers"
)

// The model supplies paths and text. Only the host chooses the executable.
type project struct{ root *os.Root }

func (p project) tools() []providers.Function {
	source := gotools.Project{Root: p.root}
	return append(source.Tools(), providers.Func("gofmt", "Check formatting with gofmt without writing to disk.", p.format))
}

func (p project) format(ctx context.Context, a gotools.FileArg) (string, error) {
	src, err := gotools.Project{Root: p.root}.Read(ctx, a)
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, filepath.Join(runtime.GOROOT(), "bin", "gofmt"))
	cmd.Stdin = strings.NewReader(src)
	cmd.Env = []string{}
	b, err := cmd.Output()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", errors.New("gofmt could not format this file")
	}
	if bytes.Equal(b, []byte(src)) {
		return "Already formatted.", nil
	}
	return "Formatting changes needed.", nil
}
