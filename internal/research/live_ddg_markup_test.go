package research

import (
	"context"
	"io"
	"net/url"
	"os"
	"testing"
)

// TestLiveDDGInterstitialMarkup fetches one real search and says what came back: whether it is the
// interstitial, and whether the parse finds a check in it. Its body is written to the gitignored
// scratch directory so a layout change can be read rather than guessed at.
//
// When a check comes back the answer is posted too, through captureDDGAnswer, so the reply is
// recorded rather than assumed.
//
// Live: it reaches duckduckgo.com and costs nothing but the request.
func TestLiveDDGInterstitialMarkup(t *testing.T) {
	if os.Getenv("KICHAT_LIVE") != "1" {
		t.Skip("KICHAT_LIVE=1 is required: this reaches duckduckgo.com")
	}
	query := "Bürostuhl hohe Rückenlehne Kopfstütze Netzrücken"
	provider := NewDuckDuckGoProvider("")
	form := url.Values{}
	form.Set("q", query)
	form.Set("b", "")
	form.Set("l", "de-de")
	form.Set("df", "m")

	resp, err := provider.client.postForm(context.Background(), provider.Endpoint, form, "de")
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if err := os.MkdirAll("../../scratch", 0o755); err != nil {
		t.Fatalf("scratch: %v", err)
	}
	if err := os.WriteFile("../../scratch/ddg-interstitial.html", body, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	t.Logf("status=%s bytes=%d content-type=%q", resp.Status, len(body), resp.Header.Get("Content-Type"))
	t.Logf("isDDGChallenge=%v", isDDGChallenge(string(body)))
	challenge, parsed := parseDDGChallenge(string(body), query, "de", provider.Endpoint)
	t.Logf("parsed=%v tiles=%d action=%q instruction=%q fields=%d page=%q",
		parsed, len(challenge.Tiles), challenge.Action, challenge.Instruction, len(challenge.Fields),
		challenge.Page)
	switch {
	case !parsed && isDDGChallenge(string(body)):
		t.Fatalf("the live interstitial no longer parses; the body is in ../../scratch/ddg-interstitial.html")
	case !parsed:
		// The identity is trusted at this moment: a results page came back instead of a check, so
		// there is nothing to answer. TestLiveDDGChallengeAnswer waits for one instead.
		t.Skip("the host served results, not a check — nothing to answer right now; " +
			"the body is in ../../scratch/ddg-interstitial.html")
	}

	captureDDGAnswer(t, provider, challenge)
}
