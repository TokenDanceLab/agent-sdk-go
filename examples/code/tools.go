package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/TokenDanceLab/agent-sdk-go"
	"github.com/TokenDanceLab/agent-sdk-go/providers"
)

// The model supplies paths and text. Only the host chooses the executable.
type project struct{ root *os.Root }
type fileArg struct {
	Path string `json:"path" jsonschema:"Relative path of a Go file, using / as the separator"`
}
type searchArg struct {
	Text string `json:"text" jsonschema:"Literal text to find in Go source"`
}

func (p project) tools() []providers.Function {
	return []providers.Function{
		providers.Func("search", "Find literal text in up to 256 small Go files. Return up to 12 matching lines.", p.search),
		providers.Func("read", "Read a Go source file up to 32 KiB.", p.read),
		providers.Func("gofmt", "Check formatting with gofmt without writing to disk.", p.format),
	}
}

func excluded(name string) bool {
	return strings.HasPrefix(name, ".") || name == "vendor" || name == "node_modules"
}

func (p project) read(ctx context.Context, a fileArg) (string, error) {
	if !fs.ValidPath(a.Path) || strings.ContainsAny(a.Path, "\\:") || !strings.HasSuffix(a.Path, ".go") {
		return "", agents.ErrDenied
	}
	path := ""
	for part := range strings.SplitSeq(a.Path, "/") {
		if excluded(part) {
			return "", agents.ErrDenied
		}
		path = filepath.Join(path, part)
		info, err := p.root.Lstat(path)
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return "", agents.ErrDenied
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	info, err := p.root.Stat(a.Path)
	const limit = 32 << 10
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return "", agents.ErrDenied
	}
	f, err := p.root.Open(a.Path)
	if err != nil {
		return "", agents.ErrDenied
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(b) > limit {
		return "", agents.ErrDenied
	}
	return string(b), nil
}

func (p project) search(ctx context.Context, a searchArg) (string, error) {
	if strings.TrimSpace(a.Text) == "" {
		return "", agents.ErrDenied
	}
	var hits []string
	files := 0
	err := fs.WalkDir(p.root.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != "." && excluded(d.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		if files == 256 {
			return fs.SkipAll
		}
		files++
		src, err := p.read(ctx, fileArg{path})
		if errors.Is(err, agents.ErrDenied) {
			return nil
		}
		if err != nil {
			return err
		}
		for i, line := range strings.Split(src, "\n") {
			if strings.Contains(line, a.Text) {
				hits = append(hits, fmt.Sprintf("%s:%d: %.200s", path, i+1, strings.TrimSpace(line)))
				if len(hits) == 12 {
					return fs.SkipAll
				}
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if len(hits) == 0 {
		return "No matches in the files searched.", nil
	}
	return strings.Join(hits, "\n"), nil
}

func (p project) format(ctx context.Context, a fileArg) (string, error) {
	src, err := p.read(ctx, a)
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
