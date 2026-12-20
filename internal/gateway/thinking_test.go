package gateway

import (
	"net/http"
	"strings"
	"testing"
)

func TestReasoningEffortIsPassedThrough(t *testing.T) {
	p := &fakeProvider{}
	s, _ := setup(p)
	for _, tc := range []struct {
		effort string
		want   string
	}{
		{"low", "low"},
		{"xhigh", "xhigh"},
		{"max", "max"},
		{"on", "on"},
	} {
		w := send(s, `{"model":"kichat","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"`+tc.effort+`"}`)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", tc.effort, w.Code, w.Body)
		}
		if got := p.requests[len(p.requests)-1].ReasoningEffort; got != tc.want {
			t.Errorf("effort %q passed as %q, want %q", tc.effort, got, tc.want)
		}
	}

	w := send(s, `{"model":"kichat","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"none"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("none: %d %s", w.Code, w.Body)
	}
	if last := p.requests[len(p.requests)-1]; last.Think == nil || *last.Think || last.ReasoningEffort != "" {
		t.Errorf("none request = %+v, want Think=false and no level", last)
	}

	before := len(p.requests)
	w = send(s, `{"model":"kichat","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"bad level!"}`)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "reasoning_effort") || len(p.requests) != before {
		t.Errorf("invalid effort accepted: %d %s", w.Code, w.Body)
	}
}
