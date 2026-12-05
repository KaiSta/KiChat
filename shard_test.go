package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kichat/internal/config"
)

// TestManagedShardsNamesOnlyTheFileThatMoved: the engram folder is only worth having if
// the start points llama.cpp at the file, and only at the one file — the weights stay
// beside their siblings, which is where the server looks for them by itself.
func TestManagedShardsNamesOnlyTheFileThatMoved(t *testing.T) {
	root := t.TempDir()
	engram := t.TempDir()
	var write = func(path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir for %s: %v", path, err)
		}
		if err := os.WriteFile(path, []byte("GGUF"), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}

	dir := filepath.Join(root, "unsloth", "Qwen4-35B-A3B-GGUF", "UD-Q4_K_M")
	first := filepath.Join(dir, "Qwen4-35B-A3B-UD-Q4_K_M-00001-of-00002.gguf")
	second := filepath.Join(dir, "Qwen4-35B-A3B-UD-Q4_K_M-00002-of-00002.gguf")
	write(first)

	settings := config.Default()
	settings.Runtime.EngramDir = engram

	// A set installed whole: llama.cpp loads the sibling from shard 1's folder, so naming
	// it again would only be a second way to say the same thing.
	write(second)
	shards, err := managedShards(config.ManagedModel{ModelPath: first}, settings, root)
	if err != nil || len(shards) != 0 {
		t.Fatalf("a whole set = %v, %v; want no shard flag", shards, err)
	}

	// The table on another disk: the same repository layout under the engram folder, which
	// is where the store installs it when the setting names one.
	if err := os.Remove(second); err != nil {
		t.Fatalf("remove the sibling: %v", err)
	}
	moved := filepath.Join(engram, "unsloth", "Qwen4-35B-A3B-GGUF", "UD-Q4_K_M", filepath.Base(second))
	write(moved)
	shards, err = managedShards(config.ManagedModel{ModelPath: first}, settings, root)
	if err != nil || len(shards) != 1 || shards[0] != moved {
		t.Fatalf("the moved table = %v, %v; want %s", shards, err, moved)
	}

	// Nowhere: refused here, naming the file, rather than after the weights have loaded.
	if err := os.Remove(moved); err != nil {
		t.Fatalf("remove the moved table: %v", err)
	}
	if _, err := managedShards(config.ManagedModel{ModelPath: first}, settings, root); err == nil ||
		!strings.Contains(err.Error(), filepath.Base(second)) {
		t.Errorf("a missing shard = %v, want an error naming %s", err, filepath.Base(second))
	}

	// A typed path is used as it is, and is checked like the projector's.
	typed := filepath.Join(engram, "table.gguf")
	write(typed)
	shards, err = managedShards(config.ManagedModel{ModelPath: first, Engram: typed}, settings, root)
	if err != nil || len(shards) != 1 || shards[0] != typed {
		t.Fatalf("a typed shard = %v, %v; want %s", shards, err, typed)
	}
	if _, err := managedShards(config.ManagedModel{ModelPath: first, Engram: typed + ".gone"}, settings, root); err == nil ||
		!strings.Contains(err.Error(), typed+".gone") {
		t.Errorf("a typed shard that is gone = %v, want an error naming it", err)
	}
}
