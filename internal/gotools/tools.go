// Package gotools provides read-only Go source tools scoped to an open directory.
package gotools

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/TokenDanceLab/agent-sdk-go"
	"github.com/TokenDanceLab/agent-sdk-go/providers"
)

type Project struct{ Root *os.Root }
type FileArg struct {
	Path string `json:"path" jsonschema:"Relative path of a Go file, using / as the separator"`
}
type SearchArg struct {
	Text string `json:"text" jsonschema:"Literal text to find in Go source"`
}

func (p Project) Tools() []providers.Function {
	return []providers.Function{
		providers.Func("search", "Find literal text in up to 256 small Go files. Return up to 12 matching lines.", p.Search),
		providers.Func("read", "Read a Go source file up to 32 KiB.", p.Read),
	}
}

func excluded(name string) bool {
	return strings.HasPrefix(name, ".") || name == "vendor" || name == "node_modules"
}

func (p Project) Read(ctx context.Context, a FileArg) (string, error) {
	if !fs.ValidPath(a.Path) || strings.ContainsAny(a.Path, "\\:") || !strings.HasSuffix(a.Path, ".go") {
		return "", agents.ErrDenied
	}
	path := ""
	for part := range strings.SplitSeq(a.Path, "/") {
		if excluded(part) {
			return "", agents.ErrDenied
		}
		path = filepath.Join(path, part)
		info, err := p.Root.Lstat(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return "", agents.Recoverable("file not found; use search to find a Go file", err)
			}
			return "", agents.ErrDenied
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", agents.ErrDenied
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	info, err := p.Root.Stat(a.Path)
	const limit = 32 << 10
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", agents.Recoverable("file not found; use search to find a Go file", err)
		}
		return "", agents.ErrDenied
	}
	if !info.Mode().IsRegular() {
		return "", agents.Recoverable("path is not a regular Go file", nil)
	}
	if info.Size() > limit {
		return "", agents.Recoverable("file exceeds the 32 KiB read limit", nil)
	}
	f, err := p.Root.Open(a.Path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", agents.Recoverable("file not found; use search to find a Go file", err)
		}
		return "", agents.ErrDenied
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return "", agents.ErrDenied
	}
	if len(b) > limit {
		return "", agents.Recoverable("file exceeds the 32 KiB read limit", nil)
	}
	return string(b), nil
}

func (p Project) Search(ctx context.Context, a SearchArg) (string, error) {
	if strings.TrimSpace(a.Text) == "" {
		return "", agents.Recoverable("search text must not be empty", nil)
	}
	var hits []string
	files := 0
	err := fs.WalkDir(p.Root.FS(), ".", func(path string, d fs.DirEntry, err error) error {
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
		src, err := p.Read(ctx, FileArg{path})
		var te *agents.ToolError
		if errors.Is(err, agents.ErrDenied) || errors.As(err, &te) {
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
