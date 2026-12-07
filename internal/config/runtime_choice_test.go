package config

import "testing"

// The file a start runs is chosen by the family stored under its path, and a path with no
// entry follows Settings. That absence is the whole default: a repair that wrote the picked
// family in would turn the next global switch into a pin nobody asked for.
func TestRuntimeForIsTheFilesOwnFamily(t *testing.T) {
	mm := ManagedModel{
		ModelPath: "/models/qwen4.gguf",
		Runtime: map[string]string{
			"/models/qwen4.gguf":  "vulkan",
			"/models/bonsai.gguf": "cpu",
		},
	}
	if got := mm.RuntimeFor("/models/qwen4.gguf"); got != "vulkan" {
		t.Errorf("pinned family = %q, want vulkan", got)
	}
	if got := mm.RuntimeFor("/models/other.gguf"); got != "" {
		t.Errorf("an unpinned file answered %q, want the empty family that means \"follow Settings\"", got)
	}
}

// A stored family this app does not know, and an entry with no family at all, are damage
// rather than a choice: both drop out, and an entry with nothing left is removed so the
// blob says "no pin" the same way an absent field does. A valid family the *current*
// source does not publish is kept — the start refuses that pair by name, and the panel
// has to show the choice the user made instead of swapping it silently.
func TestNormaliseRuntimeChoicesDropsWhatCannotBePassed(t *testing.T) {
	mm := ManagedModel{
		ModelPath: "/models/qwen4.gguf",
		Runtime: map[string]string{
			"/models/qwen4.gguf":     "vulkan",
			"/models/typo.gguf":      "vulcan",
			"/models/silent.gguf":    "",
			"   ":                    "cuda",
			"/models/openvino.gguf":  "openvino",
			"/models/rocm-copy.gguf": " rocm ",
		},
	}
	normaliseRuntimeChoices(&mm)
	want := map[string]string{
		"/models/qwen4.gguf":     "vulkan",
		"/models/openvino.gguf":  "openvino",
		"/models/rocm-copy.gguf": "rocm",
	}
	if len(mm.Runtime) != len(want) {
		t.Fatalf("Runtime = %+v, want %d entries", mm.Runtime, len(want))
	}
	for path, family := range want {
		if got := mm.Runtime[path]; got != family {
			t.Errorf("%s = %q, want %q", path, got, family)
		}
	}

	// An entry with nothing left is nil, not an empty map: the blob is JSON, and a map
	// written as `{}` is a different shape from the absent field every older blob has.
	empty := ManagedModel{Runtime: map[string]string{"/m.gguf": "nope"}}
	normaliseRuntimeChoices(&empty)
	if empty.Runtime != nil {
		t.Errorf("a repaired-empty pin list = %#v, want nil", empty.Runtime)
	}
	// And a model with no pins at all stays that way, without an allocated empty map.
	none := ManagedModel{}
	normaliseRuntimeChoices(&none)
	if none.Runtime != nil {
		t.Errorf("a model with no pins = %#v, want nil", none.Runtime)
	}
}

// The pin is one of the entry's maps, so a settings clone has to copy it: a shared map is
// written by a picker in the chat while another goroutine marshals the settings.
func TestCloneCopiesTheRuntimePins(t *testing.T) {
	in := Settings{Runtime: RuntimeSettings{Models: map[string]ManagedModel{
		"llamacpp": {
			ModelPath: "/models/qwen4.gguf",
			Runtime:   map[string]string{"/models/qwen4.gguf": "vulkan"},
		},
	}}}
	out := in.Clone()
	out.Runtime.Models["llamacpp"].Runtime["/models/qwen4.gguf"] = "cpu"
	if got := in.Runtime.Models["llamacpp"].Runtime["/models/qwen4.gguf"]; got != "vulkan" {
		t.Errorf("the original pin became %q: the clone shares the map", got)
	}
}
