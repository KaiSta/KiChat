package main

import (
	"errors"
	"os"

	"kichat/internal/hub"
	"kichat/internal/uimsg"
)

// The store's Migrate tab: models already installed by LM Studio, a migration into the
// store's own models folder, and deletion of an LM Studio copy. The disk is read on
// every call; no record of a migration is kept, because the model's new place in the
// store folder is what makes it usable.

// HubLMStudioModel is one model found in an LM Studio folder, as the Migrate tab draws
// it. Folder and Kind say where it came from; Path is the row's identity.
type HubLMStudioModel struct {
	Path   string `json:"path"`
	Name   string `json:"name"`
	Model  string `json:"model"`
	Folder string `json:"folder"`
	Kind   string `json:"kind"`
	Size   int64  `json:"size"`
}

// HubLMStudioModels lists the models in LM Studio's folders. The slice is never nil,
// because the view maps over it as soon as it arrives.
func (a *App) HubLMStudioModels() ([]HubLMStudioModel, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	models := hub.LMStudioModels(home, a.hubDownloadDir())
	out := make([]HubLMStudioModel, 0, len(models))
	for _, model := range models {
		out = append(out, HubLMStudioModel{
			Path:   model.Path,
			Name:   model.Name,
			Model:  model.Model,
			Folder: model.Folder,
			Kind:   model.Kind,
			Size:   model.Size,
		})
	}
	return out, nil
}

// HubMigrateLMStudioModel moves one LM Studio model into the store's models folder and
// answers the bytes moved. A path the list does not hold is refused, and an existing
// file in the store is never overwritten.
func (a *App) HubMigrateLMStudioModel(path string) (int64, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return 0, err
	}
	moved, err := hub.MigrateLMStudioModel(home, a.hubDownloadDir(), path)
	if err == nil {
		return moved, nil
	}
	switch {
	case errors.Is(err, hub.ErrNotLMStudioModel):
		return 0, uimsg.Errorf("hub.notLMStudioModel", path)
	case errors.Is(err, hub.ErrMigrateTargetExists):
		return 0, uimsg.Errorf("hub.migrateExists", path)
	default:
		return 0, uimsg.Errorf("hub.migrateFailed", err)
	}
}

// HubDeleteLMStudioModel deletes one model from LM Studio and answers the bytes freed.
// Like migration, it only accepts a path the list already reports.
func (a *App) HubDeleteLMStudioModel(path string) (int64, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return 0, err
	}
	freed, err := hub.DeleteLMStudioModel(home, a.hubDownloadDir(), path)
	if err == nil {
		return freed, nil
	}
	if errors.Is(err, hub.ErrNotLMStudioModel) {
		return 0, uimsg.Errorf("hub.notLMStudioModel", path)
	}
	return 0, uimsg.Errorf("hub.lmStudioDeleteFailed", err)
}
