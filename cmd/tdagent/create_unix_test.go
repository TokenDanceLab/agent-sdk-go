//go:build linux || darwin

package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestApprovalMatchesResolvedDirectory(t *testing.T) {
	base := t.TempDir()
	project := filepath.Join(base, "project")
	sub := filepath.Join(project, "sub")
	if err := os.MkdirAll(sub, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(base, "alias")
	if err := os.Symlink(sub, alias); err != nil {
		t.Fatal(err)
	}
	endpoint, _ := creationFixture(t, true)
	p := persistent(t, endpoint, privateDir(t), "--allow-create")
	id := p.session(alias + "/..")
	p.prompt(3, id, "create")
	req := p.requestPermission(id, project)
	p.reply(req.ID, req.Params.Options[0].OptionID)
	if p.next(0).Params.Update.Status != "in_progress" || p.next(0).Params.Update.Status != "completed" || p.chunk(id) != "created" {
		t.Fatal(p.out.Text())
	}
	p.stop(3, "end_turn")
	b, err := os.ReadFile(req.Params.ToolCall.Content[0].Path)
	if err != nil || string(b) != proposal {
		t.Fatal("approved file differs", err)
	}
	if _, err = os.Stat(filepath.Join(base, "count.go")); !os.IsNotExist(err) {
		t.Fatal("wrong directory", err)
	}
}
