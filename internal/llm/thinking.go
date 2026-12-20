package llm

import (
	"encoding/json"
	"strings"
)

// Reasoning level spellings shared by the providers. They are canonical names in
// this package's own vocabulary: the wire formats differ ("off" is "none" for
// some APIs and boolean false for others), and ModelInfo advertises these forms.
const (
	ReasoningOff = "off"
	ReasoningOn  = "on"
)

// NormaliseReasoningLevel maps the boolean and synonym spellings a model advertises
// onto the canonical ones. Named levels are passed through lower-cased.
func NormaliseReasoningLevel(raw string) string {
	switch v := strings.ToLower(strings.TrimSpace(raw)); v {
	case "none", "false", "disabled":
		return ReasoningOff
	case "true", "enabled":
		return ReasoningOn
	default:
		return v
	}
}

// CleanThinkingLevels normalises a model's advertised level list and removes
// duplicates, keeping the order the model published.
func CleanThinkingLevels(raw []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(raw))
	for _, entry := range raw {
		level := NormaliseReasoningLevel(entry)
		if level == "" || seen[level] {
			continue
		}
		seen[level] = true
		out = append(out, level)
	}
	return out
}

// AdvertisedThinkingLevel returns the canonical level when the model offers it,
// and empty otherwise. A persisted chat can keep a level after a model change
// or a catalogue update, so only the selected model's own list reaches the wire.
func AdvertisedThinkingLevel(level string, offered []string) string {
	level = NormaliseReasoningLevel(level)
	if level == "" {
		return ""
	}
	for _, candidate := range offered {
		if NormaliseReasoningLevel(candidate) == level {
			return level
		}
	}
	return ""
}

// levelsFromJSON reads a JSON array of strings and booleans, the shape models use
// for thinking levels in /props and /api/show. Values that are neither are ignored.
func levelsFromJSON(raw json.RawMessage) []string {
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil
	}
	return levelsFromRawItems(items)
}

func levelsFromRawItems(items []json.RawMessage) []string {
	levels := make([]string, 0, len(items))
	for _, item := range items {
		var s string
		if err := json.Unmarshal(item, &s); err == nil {
			levels = append(levels, s)
			continue
		}
		var b bool
		if err := json.Unmarshal(item, &b); err == nil {
			if b {
				levels = append(levels, ReasoningOn)
			} else {
				levels = append(levels, ReasoningOff)
			}
		}
	}
	return CleanThinkingLevels(levels)
}
