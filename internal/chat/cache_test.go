package chat

import (
	"math"
	"testing"

	"kichat/internal/llm"
	"kichat/internal/store"
)

func hits(n int) *int { return &n }

func TestSummariseCacheWeightsByTokensAndSkipsUnreported(t *testing.T) {
	assistant := string(llm.RoleAssistant)
	summary := SummariseCache([]store.Message{
		// A short reply with no cache hits must not weigh as much as a long one.
		{Role: assistant, PromptTokens: 100, CacheHitTokens: hits(0)},
		{Role: assistant, PromptTokens: 1000, CacheHitTokens: hits(800)},
		// Unreported: left out rather than counted as a miss.
		{Role: assistant, PromptTokens: 5000},
		// The user's prompt has no cache accounting of its own.
		{Role: string(llm.RoleUser), PromptTokens: 2000, CacheHitTokens: hits(2000)},
		// A reported reply without a prompt has no rate to contribute.
		{Role: assistant, PromptTokens: 0, CacheHitTokens: hits(0)},
	})
	if summary.Replies != 2 {
		t.Errorf("replies = %d, want 2 reported assistant replies", summary.Replies)
	}
	if summary.PromptTokens != 1100 || summary.CachedTokens != 800 {
		t.Errorf("totals = %d/%d, want 800/1100", summary.CachedTokens, summary.PromptTokens)
	}
	if math.Abs(summary.HitRate-800.0/1100.0) > 1e-9 {
		t.Errorf("weighted hit rate = %v, want %v", summary.HitRate, 800.0/1100.0)
	}
	if math.Abs(summary.LastHitRate-0.8) > 1e-9 {
		t.Errorf("last reply rate = %v, want 0.8", summary.LastHitRate)
	}
}

func TestSummariseCacheIsEmptyWithoutReportedReplies(t *testing.T) {
	summary := SummariseCache([]store.Message{
		{Role: string(llm.RoleAssistant), PromptTokens: 100},
	})
	if summary.Replies != 0 || summary.PromptTokens != 0 || summary.CachedTokens != 0 {
		t.Errorf("summary = %+v, want zero when no reply reported a cache count", summary)
	}
}
