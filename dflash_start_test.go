package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"kichat/internal/config"
)

// A DFlash drafter is a second GGUF beside the model. With no stored choice the start
// turns it on with the recommended count, and a stored 0 turns it off without removing
// the file — the same three states as MTP.
func TestAManagedStartUsesTheDFlashDrafterBesideTheModel(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the command line is read from /proc")
	}
	models := t.TempDir()
	model := writeModelFile(t, models)
	draft := filepath.Join(models, "dflash-weights-Q4_K_M.gguf")
	if err := os.WriteFile(draft, []byte("GGUF"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, argv := startManagedForArgv(t, config.ManagedModel{ModelPath: model})

	if !hasFlagValue(argv, "--model-draft", draft) {
		t.Errorf("the running server's command line is %v, want --model-draft %s", argv, draft)
	}
	if !hasFlagValue(argv, "--spec-type", "draft-dflash") {
		t.Errorf("the command line is %v, want --spec-type draft-dflash", argv)
	}
	if !hasFlagValue(argv, "--spec-draft-n-max", "15") {
		t.Errorf("the command line is %v, want --spec-draft-n-max 15", argv)
	}
	if hasFlagValue(argv, "--spec-type", "draft-mtp") {
		t.Errorf("a DFlash start also sent MTP: %v", argv)
	}
}

// A stored count is used as it is; a stored 0 is a deliberate off and sends nothing.
func TestTheStoredDFlashCountAndOffAreRespected(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the command line is read from /proc")
	}
	models := t.TempDir()
	model := writeModelFile(t, models)
	if err := os.WriteFile(filepath.Join(models, "dflash-weights-Q4_K_M.gguf"), []byte("GGUF"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, chosen := startManagedForArgv(t, config.ManagedModel{
		ModelPath: model,
		DFlash:    map[string]int{model: 8},
	})
	if !hasFlagValue(chosen, "--spec-draft-n-max", "8") {
		t.Errorf("stored count 8 = %v, want --spec-draft-n-max 8", chosen)
	}

	_, off := startManagedForArgv(t, config.ManagedModel{
		ModelPath: model,
		DFlash:    map[string]int{model: 0},
	})
	if hasFlagValue(off, "--model-draft", filepath.Join(models, "dflash-weights-Q4_K_M.gguf")) {
		t.Errorf("a stored off still sent the drafter: %v", off)
	}
	if hasFlagValue(off, "--spec-type", "draft-dflash") || hasFlagValue(off, "--spec-draft-n-max", "15") {
		t.Errorf("a stored off still sent DFlash flags: %v", off)
	}
}
