package main

import (
	"strings"
	"testing"
	"time"

	"kichat/internal/config"
	"kichat/internal/peer"
)

// peerTestApp is an unlocked app with sharing off. These tests are about the
// rules around guests, and a listener would bind a port on whatever machine runs
// the suite; the release check would make a network request.
func peerTestApp(t *testing.T) *App {
	t.Helper()
	a := databaseTestEnv(t)()
	if err := a.init(); err != nil {
		t.Fatalf("init: %v", err)
	}
	// No keyring here, so the first unlock is what creates the key.
	if err := a.UnlockDatabase("a passphrase long enough"); err != nil {
		t.Fatalf("UnlockDatabase: %v", err)
	}
	settings := a.Settings()
	settings.Peer.Enabled = false
	settings.Peer.ID = "host-id"
	settings.Updates.CheckDaily = false
	if _, err := a.SaveSettings(settings); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}
	return a
}

// TestSavingSettingsKeepsThePairedGuests pins the rule every out-of-band field
// follows: the panel's draft is not the record.
//
// A pairing happens while the settings screen is open — the guest redeems a code
// against the running listener, and the host's draft was read before that. A save
// from that draft must not put the old guest list back, or a machine that has just
// joined is silently unpaired by somebody changing the theme.
func TestSavingSettingsKeepsThePairedGuests(t *testing.T) {
	a := peerTestApp(t)
	// The pairing is what writes a guest, and it reaches the settings through the
	// resolver rather than through a save — the same path a real redemption takes.
	resolver := peerResolver{app: a}
	if err := resolver.Paired(peer.Client{
		ID:        "guest-1",
		Name:      "Laptop",
		Token:     "token-1",
		CreatedAt: time.Unix(100, 0),
	}); err != nil {
		t.Fatalf("Paired: %v", err)
	}

	// A draft the window read before the pairing, with the identity cleared too:
	// neither field is a control in that form.
	draft := a.Settings()
	draft.Peer.Guests = nil
	draft.Peer.ID = ""
	draft.Theme = "light"
	next, err := a.SaveSettings(draft)
	if err != nil {
		t.Fatalf("second SaveSettings: %v", err)
	}
	if len(next.Peer.Guests) != 1 || next.Peer.Guests[0].ID != "guest-1" {
		t.Fatalf("guests = %+v, want the paired guest kept", next.Peer.Guests)
	}
	if next.Peer.ID != "host-id" {
		t.Fatalf("peer id = %q, want the stored identity kept", next.Peer.ID)
	}
}

// TestRevokingAGuestDropsItsCachedToken is the revocation rule with the listener's
// token cache in front of it: the cache exists so a request does not hit the
// keyring, and it must not survive the revocation that is supposed to end the
// guest's access.
func TestRevokingAGuestDropsItsCachedToken(t *testing.T) {
	a := peerTestApp(t)
	if err := (peerResolver{app: a}).Paired(peer.Client{
		ID:        "guest-1",
		Name:      "Laptop",
		Token:     "token-1",
		CreatedAt: time.Unix(100, 0),
	}); err != nil {
		t.Fatalf("Paired: %v", err)
	}
	// Warm the cache the way the listener does, so the check below is about the
	// invalidation rather than about a list that was never built.
	if clients := a.peerClients(); len(clients) != 1 || clients[0].Token != "token-1" {
		t.Fatalf("clients = %+v, want the paired guest and its token", clients)
	}

	if err := a.RevokePeerGuest("guest-1"); err != nil {
		t.Fatalf("RevokePeerGuest: %v", err)
	}
	if clients := a.peerClients(); len(clients) != 0 {
		t.Fatalf("clients = %+v, want none authorised after revoking", clients)
	}
	if token, ok := a.secrets.Get(config.PeerGuestTokenName("guest-1")); ok && strings.TrimSpace(token) != "" {
		t.Fatalf("stored token = %q, want it cleared", token)
	}
}

// TestRePairingAGuestReplacesTheCachedToken is the other half of the cache's
// lifetime: the guest list keeps the same id, so nothing but an explicit drop can
// tell the listener that the token behind it changed.
func TestRePairingAGuestReplacesTheCachedToken(t *testing.T) {
	a := peerTestApp(t)
	resolver := peerResolver{app: a}
	pair := func(token string) {
		t.Helper()
		if err := resolver.Paired(peer.Client{
			ID:        "guest-1",
			Name:      "Laptop",
			Token:     token,
			CreatedAt: time.Unix(100, 0),
		}); err != nil {
			t.Fatalf("Paired(%q): %v", token, err)
		}
	}

	pair("token-1")
	if clients := a.peerClients(); len(clients) != 1 || clients[0].Token != "token-1" {
		t.Fatalf("clients = %+v, want token-1", clients)
	}
	pair("token-2")
	clients := a.peerClients()
	if len(clients) != 1 || clients[0].Token != "token-2" {
		t.Fatalf("clients = %+v, want the re-paired token-2", clients)
	}
}

// TestPeerBackendIDsAreDerivedFromTheHost is what keeps a re-pairing from
// producing a second backend entry: the id has to come from the host's identity
// rather than from when the pairing happened.
func TestPeerBackendIDsAreDerivedFromTheHost(t *testing.T) {
	first := peerBackendID("A1B2-C3D4", "Werkstatt", "https://192.168.1.20:9977")
	second := peerBackendID("A1B2-C3D4", "Werkstatt", "https://10.0.0.9:9977")
	if first != second {
		t.Fatalf("ids differ for one host: %q and %q", first, second)
	}
	if !strings.HasPrefix(first, "peer-") || strings.ContainsAny(first, " :/") {
		t.Fatalf("id = %q, want a reference a model can carry", first)
	}
	if fromName := peerBackendID("", "Mein Laptop", ""); fromName == first {
		t.Fatalf("a host without an id reused %q", first)
	}
}
