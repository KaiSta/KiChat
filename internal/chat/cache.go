package chat

import (
	"kichat/internal/llm"
	"kichat/internal/store"
)

// CacheSummary is how much of a chat's input the backend served from its prompt
// cache. HitRate is weighted by tokens, not the mean of per-reply percentages:
// a long prompt and a short one do not cost the same. Only replies that
// reported a cache count are counted, so a backend that sends nothing does not
// look like one that always misses.
type CacheSummary struct {
	Replies      int     `json:"replies"`
	PromptTokens int     `json:"promptTokens"`
	CachedTokens int     `json:"cachedTokens"`
	HitRate      float64 `json:"hitRate"`
	LastHitRate  float64 `json:"lastHitRate"`
}

// SummariseCache builds the chat-level summary from its stored messages.
func SummariseCache(messages []store.Message) CacheSummary {
	var s CacheSummary
	for _, m := range messages {
		if m.Role != string(llm.RoleAssistant) || m.CacheHitTokens == nil || m.PromptTokens <= 0 {
			continue
		}
		s.Replies++
		s.PromptTokens += m.PromptTokens
		s.CachedTokens += *m.CacheHitTokens
		s.LastHitRate = float64(*m.CacheHitTokens) / float64(m.PromptTokens)
	}
	if s.PromptTokens > 0 {
		s.HitRate = float64(s.CachedTokens) / float64(s.PromptTokens)
	}
	return s
}
