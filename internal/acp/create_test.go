package acp

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestInterruptedCreate(t *testing.T) {
	const contents = "package example\n"
	if os.Getenv("SDK_FILE_EXIT") == "after-link" {
		base, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		root, err := os.OpenRoot(filepath.Join(base, "project"))
		if err != nil {
			t.Fatal(err)
		}
		dir, err := storagePath(filepath.Join(base, "state"))
		if err != nil {
			t.Fatal(err)
		}
		cfg := Config{SessionDir: dir, AllowCreate: true}
		s := &session{root: root}
		if _, err = cfg.attach(s, "example", true); err != nil {
			t.Fatal(err)
		}
		if err = s.publish(t.Context(), "op", newFile{Path: "sample.go", Content: contents}); err != nil {
			t.Fatal(err)
		}
		os.Exit(82)
	}
	for _, mode := range []string{"created", "same content different file", "modified", "missing"} {
		t.Run(mode, func(t *testing.T) {
			base := t.TempDir()
			dir, state := filepath.Join(base, "project"), filepath.Join(base, "state")
			for _, path := range []string{dir, state} {
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, exe, "-test.run=^TestInterruptedCreate$")
			cmd.Dir = base
			cmd.Env = append(os.Environ(), "SDK_FILE_EXIT=after-link", "AGENT_BASE_URL=", "AGENT_MODEL=")
			out, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 82 {
				t.Fatal(err, string(out))
			}
			path := filepath.Join(dir, "sample.go")
			// Stat a handle before replacing the path. Windows may obtain the
			// ID for a path-based FileInfo only when SameFile is called.
			original, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			info, err := original.Stat()
			if err = errors.Join(err, original.Close()); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "same content different file":
				if err := os.Rename(path, path+".orig"); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
					t.Fatal(err)
				}
			case "modified":
				if err := os.WriteFile(path, []byte("package changed"), 0600); err != nil {
					t.Fatal(err)
				}
			case "missing":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("AGENT_BASE_URL", "")
			t.Setenv("AGENT_MODEL", "")
			storage, err := storagePath(state)
			if err != nil {
				t.Fatal(err)
			}
			cfg := Config{SessionDir: storage, AllowCreate: true}
			for range 2 {
				root, err := os.OpenRoot(dir)
				if err != nil {
					t.Fatal(err)
				}
				s := &session{root: root}
				if _, err = cfg.attach(s, "example", false); err != nil {
					t.Fatal(err)
				}
				if s.lastCreate == nil || s.lastCreate.ID != "op" || s.lastCreate.Confirmed != (mode == "created") {
					t.Fatal(s.lastCreate)
				}
				if mode != "created" && s.canCreate(newFile{Path: "another.go", Content: contents}) {
					t.Fatal("issued another write while unresolved")
				}
				s.close()
			}
			data, err := os.ReadFile(path)
			if mode == "missing" {
				if !os.IsNotExist(err) {
					t.Fatal("replayed missing write", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if mode == "modified" && string(data) != "package changed" || mode != "modified" && string(data) != contents {
				t.Fatal("rewrote data")
			}
			after, err := os.Stat(path)
			if err != nil || os.SameFile(info, after) != (mode != "same content different file") {
				t.Fatal("unexpected file identity", err)
			}
		})
	}
}

func TestCreateScope(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	s := session{root: root}
	for _, name := range []string{"../sample.go", "src/file.go", "file.txt", "/absolute.go", "hidden/.file.go", ".file.go", "x.go:stream", "a\\b.go"} {
		if s.canCreate(newFile{Path: name, Content: "package p"}) {
			t.Fatal(name)
		}
	}
	if s.canCreate(newFile{Path: "x.go", Content: strings.Repeat("x", maxCreate+1)}) {
		t.Fatal("oversize proposal")
	}
}

func TestCreationStatusOutlivesPrompt(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, status := range []string{"completed", "failed"} {
		s := server{ctx: t.Context(), out: make(chan object, 1), written: make(chan error, 1)}
		s.written <- nil
		s.finishTool(ctx, "session", toolNotice{Name: createTool, ID: "id"}, status)
		select {
		case msg := <-s.out:
			update := msg["params"].(object)["update"].(object)
			if update["status"] != status || update["toolCallId"] != "id" {
				t.Fatal(update)
			}
		default:
			t.Fatal("lost terminal update after prompt cancellation")
		}
	}
}
