package main

import (
	"os"
	"path/filepath"
	"testing"

	"kichat/internal/uimsg"
)

// TestHubLMStudioModelsSendsAnEmptyListNotNull: the Migrate tab maps over the answer
// immediately, so a machine without LM Studio must receive [] rather than null.
func TestHubLMStudioModelsSendsAnEmptyListNotNull(t *testing.T) {
	a := hubTestApp(t)

	models, err := a.HubLMStudioModels()
	if err != nil {
		t.Fatalf("HubLMStudioModels: %v", err)
	}
	if models == nil {
		t.Fatal("models is a nil slice, which reaches the view as null")
	}
	if body := hubJSON(t, models); body != "[]" {
		t.Errorf("body = %s, want []", body)
	}
}

// TestHubMigrateLMStudioModelMovesIntoTheStoreAndListsItInstalled: the whole feature
// through the bridge: the row comes from LM Studio's default folder, migration moves it
// into the store's folder, and the Installed tab sees it without any settings change.
func TestHubMigrateLMStudioModelMovesIntoTheStoreAndListsItInstalled(t *testing.T) {
	a := hubTestApp(t)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	source := filepath.Join(home, ".lmstudio", "models", "org", "Repo-GGUF", "Model-Q4_K_M.gguf")
	if err := os.MkdirAll(filepath.Dir(source), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(source, make([]byte, 12), 0o644); err != nil {
		t.Fatal(err)
	}

	models, err := a.HubLMStudioModels()
	if err != nil {
		t.Fatalf("HubLMStudioModels: %v", err)
	}
	if len(models) != 1 {
		t.Fatalf("models = %s, want the LM Studio row", hubJSON(t, models))
	}
	if models[0].Path != source || models[0].Name != "Model-Q4_K_M.gguf" ||
		models[0].Model != filepath.Join("org", "Repo-GGUF") ||
		models[0].Kind != "lmstudio" || models[0].Size != 12 {
		t.Errorf("row = %s, want the source's path, name, model, kind and size", hubJSON(t, models[0]))
	}

	moved, err := a.HubMigrateLMStudioModel(source)
	if err != nil {
		t.Fatalf("HubMigrateLMStudioModel: %v", err)
	}
	if moved != 12 {
		t.Errorf("moved %d bytes, want 12", moved)
	}
	installed, err := a.HubInstalled()
	if err != nil {
		t.Fatalf("HubInstalled: %v", err)
	}
	want := filepath.Join(a.hubDownloadDir(), "org", "Repo-GGUF", "Model-Q4_K_M.gguf")
	if len(installed) != 1 || installed[0].Path != want || installed[0].Name != "Model-Q4_K_M.gguf" || installed[0].Size != 12 {
		t.Fatalf("installed = %s, want %q", hubJSON(t, installed), want)
	}
	if _, err := os.Stat(source); !os.IsNotExist(err) {
		t.Errorf("source still exists after migration: %v", err)
	}
	left, err := a.HubLMStudioModels()
	if err != nil {
		t.Fatalf("HubLMStudioModels after migration: %v", err)
	}
	if len(left) != 0 {
		t.Errorf("models after migration = %s, want []", hubJSON(t, left))
	}
}

// TestHubLMStudioErrorsCarryTranslationCodes: refusals travel as uimsg codes so the
// window can show them in its own language instead of raw Go or path errors.
func TestHubLMStudioErrorsCarryTranslationCodes(t *testing.T) {
	a := hubTestApp(t)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	missing := filepath.Join(home, "not-there.gguf")
	for name, call := range map[string]func(string) (int64, error){
		"migrate": a.HubMigrateLMStudioModel,
		"delete":  a.HubDeleteLMStudioModel,
	} {
		_, err := call(missing)
		msg, ok := uimsg.Parse(err.Error())
		if !ok || msg.Code != "hub.notLMStudioModel" {
			t.Errorf("%s unknown path error = %v, want code hub.notLMStudioModel", name, err)
		}
	}

	source := filepath.Join(home, ".lmstudio", "models", "org", "Repo-GGUF", "Model-Q4_K_M.gguf")
	if err := os.MkdirAll(filepath.Dir(source), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(source, []byte("source"), 0o644); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(a.hubDownloadDir(), "org", "Repo-GGUF", "Model-Q4_K_M.gguf")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("already there"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = a.HubMigrateLMStudioModel(source)
	msg, ok := uimsg.Parse(err.Error())
	if !ok || msg.Code != "hub.migrateExists" {
		t.Errorf("collision error = %v, want code hub.migrateExists", err)
	}
}
