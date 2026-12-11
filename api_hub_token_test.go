package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"kichat/internal/config"
	"kichat/internal/hub"
)

// authServer answers every store request with an empty list, and records the Authorization
// header each request carried.
func authServer(t *testing.T) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("[]"))
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string{}, seen...)
	}
}

// TestSetHFTokenReachesTheClientAndStaysOutOfTheSettings is the token's whole contract: it
// is stored where secrets go, the store sends it from the next request on — through the
// client the download queue already holds — and no copy of it reaches the settings blob or
// the bridge.
func TestSetHFTokenReachesTheClientAndStaysOutOfTheSettings(t *testing.T) {
	a := hubTestApp(t)
	srv, seen := authServer(t)
	a.hubAPI = hub.NewClient(hub.WithBaseURL(srv.URL))

	// Public work needs no token, and asks for none.
	if _, err := a.HubSearch("qwen", "", 5); err != nil {
		t.Fatalf("HubSearch: %v", err)
	}
	if got := seen(); len(got) != 1 || got[0] != "" {
		t.Fatalf("authorization = %v, want one request with no token", got)
	}

	if err := a.SetHFToken("  hf_example_token  "); err != nil {
		t.Fatalf("SetHFToken: %v", err)
	}
	if stored, ok := a.secrets.Get(config.HFTokenKeyName); !ok || stored != "hf_example_token" {
		t.Errorf("stored token = %q, %v; want the trimmed token in the secret store", stored, ok)
	}
	status, err := a.GetSecretStatus()
	if err != nil {
		t.Fatalf("GetSecretStatus: %v", err)
	}
	if !status.HFKeySet {
		t.Error("a stored token is not reported, so the store cannot enable a gated row")
	}
	if body := hubJSON(t, a.Settings()); strings.Contains(body, "hf_example_token") {
		t.Errorf("the token crossed into the settings: %s", body)
	}

	// The client the store already holds takes the token, which is also the queue's
	// client: a second client would leave pending downloads without it.
	if _, err := a.HubSearch("qwen", "", 5); err != nil {
		t.Fatalf("HubSearch: %v", err)
	}
	if got := seen(); got[len(got)-1] != "Bearer hf_example_token" {
		t.Errorf("authorization = %q, want the saved token", got[len(got)-1])
	}
	// A client built later reads the same secret.
	if got := a.hubToken(); got != "hf_example_token" {
		t.Errorf("hubToken() = %q, want the stored token", got)
	}

	// Empty removes it, which is how a token comes off a shared machine.
	if err := a.SetHFToken(""); err != nil {
		t.Fatalf("SetHFToken(\"\"): %v", err)
	}
	status, err = a.GetSecretStatus()
	if err != nil {
		t.Fatalf("GetSecretStatus: %v", err)
	}
	if status.HFKeySet {
		t.Error("a removed token is still reported as stored")
	}
	if _, err := a.HubSearch("qwen", "", 5); err != nil {
		t.Fatalf("HubSearch: %v", err)
	}
	if got := seen(); got[len(got)-1] != "" {
		t.Errorf("authorization = %q after the token was removed", got[len(got)-1])
	}
}

// TestHubSearchCarriesTheSavedToken: a repository can need a token to read at all, so the
// listing an authenticated account gets is the one that matters. The token reaches the
// request the client builds from the secret store.
func TestHubSearchCarriesTheSavedToken(t *testing.T) {
	a := hubTestApp(t)
	srv, seen := authServer(t)
	a.hubAPI = hub.NewClient(hub.WithBaseURL(srv.URL))
	if err := a.SetHFToken("hf_search_token"); err != nil {
		t.Fatalf("SetHFToken: %v", err)
	}
	if _, err := a.HubSearch("flux", "", 5); err != nil {
		t.Fatalf("HubSearch: %v", err)
	}
	got := seen()
	if len(got) == 0 || got[len(got)-1] != "Bearer hf_search_token" {
		t.Errorf("authorization = %v, want the saved token", got)
	}
}
