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
	write := func(path string) {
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

	// A model outside the models root has no relative path to carry over, so there is no
	// counterpart under the engram folder to look in: the same rule the folder scan applies,
	// and the set is refused by name instead of pointing at a file that cannot be there.
	if _, err := managedShards(config.ManagedModel{ModelPath: first}, settings, filepath.Join(root, "not-the-root")); err == nil ||
		!strings.Contains(err.Error(), filepath.Base(second)) {
		t.Errorf("a missing shard outside the store = %v, want an error naming %s", err, filepath.Base(second))
	}
}

// TestManagedShardsNamesASharedEngramTable: ISTA-DASLab's second file is a shared
// table in ngram/ with a different name from the shard; the start has to pass it with
// --shard/--ple because llama.cpp cannot find it by the first shard's name.
func TestManagedShardsNamesASharedEngramTable(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "ISTA-DASLab", "Qwen4-35B-A3B-GSQ-RCO-GGUF")
	first := filepath.Join(repo, "Qwen4-35B-A3B-GSQ-RCO-IQ3_XXS-00001-of-00002.gguf")
	table := filepath.Join(repo, "ngram", "Qwen4-35B-A3B-ngram-Q8_0.gguf")
	for _, path := range []string{first, table} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
		}
		if err := os.WriteFile(path, []byte("GGUF"), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	shards, err := managedShards(config.ManagedModel{ModelPath: first}, config.Default(), root)
	if err != nil {
		t.Fatalf("managedShards: %v", err)
	}
	if len(shards) != 1 || shards[0] != table {
		t.Fatalf("shards = %v, want %s", shards, table)
	}

	// The same table in the configured engram folder is passed from there.
	engram := t.TempDir()
	moved := filepath.Join(engram, "ISTA-DASLab", "Qwen4-35B-A3B-GSQ-RCO-GGUF", "ngram", filepath.Base(table))
	if err := os.MkdirAll(filepath.Dir(moved), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(moved), err)
	}
	if err := os.Remove(table); err != nil {
		t.Fatalf("remove root table: %v", err)
	}
	if err := os.WriteFile(moved, []byte("GGUF"), 0o644); err != nil {
		t.Fatalf("write moved table: %v", err)
	}
	settings := config.Default()
	settings.Runtime.EngramDir = engram
	shards, err = managedShards(config.ManagedModel{ModelPath: first}, settings, root)
	if err != nil {
		t.Fatalf("managedShards with engram folder: %v", err)
	}
	if len(shards) != 1 || shards[0] != moved {
		t.Fatalf("shards = %v, want the engram-folder table %s", shards, moved)
	}
}
