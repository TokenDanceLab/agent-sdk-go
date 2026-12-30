//go:build linux || darwin

package acp

import (
	"os"
	"testing"
)

func TestPrivateStorageRecheckedAtOpen(t *testing.T) {
	store, project := t.TempDir(), t.TempDir()
	if err := os.Chmod(store, 0700); err != nil {
		t.Fatal(err)
	}
	canonical, err := storagePath(store)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{SessionDir: canonical, Offline: true}
	root, err := os.OpenRoot(project)
	if err != nil {
		t.Fatal(err)
	}
	s := &session{root: root}
	defer s.close()
	if err := os.Chmod(store, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.attach(s, "test", true); err == nil {
		t.Fatal("shared directory accepted")
	}
	if entries, err := os.ReadDir(store); err != nil || len(entries) != 0 {
		t.Fatal(entries, err)
	}
}
