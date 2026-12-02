package research

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/PuerkitoBio/goquery"
)

// liveAnswerProbes is how many searches the capture may spend waiting for a check. The check is
// served per client and per burst rather than on demand, so catching one is a matter of asking a
// few times from the same identity that has been refused before.
const liveAnswerProbes = 8

// TestLiveDDGChallengeAnswer waits for a real bot check — asking until one comes back — and records
// what the host does with the answer.
//
// That is the measurement the wording and the request shape depend on: a verdict (the host read the
// ticks and drew another puzzle) and an automation refusal (the answer was never treated as an
// answer) both come back as check markup, so what separates them is recorded rather than assumed —
// whether the squares are new, what the modal says, the status, and what the answer's request
// claimed about where it came from.
//
// Live: it reaches duckduckgo.com, and it asks more than once on purpose.
func TestLiveDDGChallengeAnswer(t *testing.T) {
	if os.Getenv("KICHAT_LIVE") != "1" {
		t.Skip("KICHAT_LIVE=1 is required: this reaches duckduckgo.com")
	}
	query := "Bürostuhl hohe Rückenlehne Kopfstütze Netzrücken"
	provider := NewDuckDuckGoProvider("")
	if err := os.MkdirAll("../../scratch", 0o755); err != nil {
		t.Fatalf("scratch: %v", err)
	}

	form := url.Values{}
	form.Set("q", query)
	form.Set("b", "")
	form.Set("l", "de-de")
	form.Set("df", "m")

	var challenge Challenge
	var parsed bool
	for probe := 1; probe <= liveAnswerProbes; probe++ {
		resp, err := provider.client.postForm(context.Background(), provider.Endpoint, form, "de")
		if err != nil {
			t.Fatalf("probe %d: request: %v", probe, err)
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		if readErr != nil {
			t.Fatalf("probe %d: read: %v", probe, readErr)
		}
		checked := isDDGChallenge(string(body))
		t.Logf("probe %d: status=%s bytes=%d check=%v", probe, resp.Status, len(body), checked)
		if !checked {
			time.Sleep(200 * time.Millisecond)
			continue
		}
		if err := os.WriteFile("../../scratch/ddg-interstitial.html", body, 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
		challenge, parsed = parseDDGChallenge(string(body), query, "de", provider.Endpoint)
		break
	}
	if !parsed {
		t.Skipf("no check came back in %d searches — the identity is trusted at the moment, "+
			"so there is no answer to record", liveAnswerProbes)
	}
	captureDDGAnswer(t, provider, challenge)
}

// captureDDGAnswer answers a live check and records everything the reply says about it.
//
// One tile is fetched over the client that was issued the check, so a broken picture is reported as
// broken rather than drawn as a blank square. Every square is then ticked: which ones hold a duck is
// not knowable here, so a verdict must be a refusal of the ticks rather than of the request.
func captureDDGAnswer(t *testing.T, provider *DuckDuckGoProvider, challenge Challenge) {
	t.Helper()
	rememberChallenge(challenge)
	t.Cleanup(ClearPendingChallenge)

	picture, contentType, err := provider.fetchTile(context.Background(), challenge.Tiles[0].Name)
	if err != nil {
		t.Fatalf("tile %s (%s): %v", challenge.Tiles[0].Name, challenge.Tiles[0].URL, err)
	}
	t.Logf("tile %s: %d bytes of %s", challenge.Tiles[0].Name, len(picture), contentType)

	answerForm := url.Values{}
	for name, value := range challenge.Fields {
		answerForm.Set(name, value)
	}
	for _, tile := range challenge.Tiles {
		answerForm.Set(tile.Name, "on")
	}
	from, _ := url.Parse(challenge.Page)
	answer, postErr := provider.client.postFormFromPage(context.Background(), challenge.Action,
		answerForm, "de", from)
	if postErr != nil {
		t.Fatalf("posting the answer: %v", postErr)
	}
	defer answer.Body.Close()
	reply, readErr := io.ReadAll(io.LimitReader(answer.Body, 4<<20))
	if readErr != nil {
		t.Fatalf("reading the answer's reply: %v", readErr)
	}
	if err := os.WriteFile("../../scratch/ddg-answer.html", reply, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	next, isCheck := parseDDGChallenge(string(reply), challenge.Query, "de", challenge.Action)
	modal := modalText(string(reply))
	summary := []string{"request: POST " + challenge.Action}
	// What the request carries, read out of the request text the client itself builds: a summary
	// that spells these out by hand drifts from the wire — the first version printed the page's
	// whole address on the Origin line, which no browser ever sends.
	head := provider.client.requestText(parseURLOrFail(t, challenge.Action), answerForm, "de", from)
	for _, name := range []string{"Origin", "Referer", "Sec-Fetch-Site", "Sec-Fetch-Mode",
		"Sec-Fetch-Dest"} {
		value, ok := requestHeader(head, name)
		if !ok {
			t.Fatalf("the answer's request has no %s header:\n%s", name, head)
		}
		summary = append(summary, "  "+name+": "+value)
	}
	summary = append(summary,
		"status: "+answer.Status,
		"location: "+answer.Header.Get("Location"),
		"cookies: "+strings.Join(answer.Header.Values("Set-Cookie"), " | "),
		"modal: "+modal,
	)
	if err := os.WriteFile("../../scratch/ddg-answer.txt", []byte(strings.Join(summary, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	t.Logf("answer status=%s bytes=%d location=%q check-again=%v",
		answer.Status, len(reply), answer.Header.Get("Location"), isCheck)
	t.Logf("answer modal=%q", modal)
	switch {
	case answer.StatusCode == http.StatusBadRequest:
		t.Fatalf("the host could not read the answer at all: %s", answer.Status)
	case !isCheck:
		t.Logf("the reply is not a check: the answer was handled as a page request, not as an answer")
	case sameTiles(challenge, next):
		t.Logf("the same %d squares came back: the answer was not taken — a refusal, not a verdict",
			len(next.Tiles))
	default:
		t.Logf("a different set of %d squares came back: the host read and judged the answer",
			len(next.Tiles))
	}
}

// TestRequestHeaderReadsTheRequestText pins the capture's reader. The summary takes Origin, Referer
// and the fetch metadata out of the request the client builds, so the Origin line is scheme and
// host while the Referer is the page's whole address — never one string standing in for both, which
// is how the first version of the summary read.
func TestRequestHeaderReadsTheRequestText(t *testing.T) {
	client := newBrowserClient(chromeWindows)
	target, err := url.Parse("https://duckduckgo.com/anomaly.js?cc=sre")
	if err != nil {
		t.Fatalf("parse target: %v", err)
	}
	from, err := url.Parse("https://html.duckduckgo.com/html/")
	if err != nil {
		t.Fatalf("parse page: %v", err)
	}
	head := client.requestText(target, url.Values{"ct": {"x"}}, "de", from)
	for name, want := range map[string]string{
		"Origin":         "https://html.duckduckgo.com",
		"Referer":        "https://html.duckduckgo.com/html/",
		"Sec-Fetch-Site": "same-site",
	} {
		got, ok := requestHeader(head, name)
		if !ok || got != want {
			t.Errorf("%s = %q (%v), want %q", name, got, ok, want)
		}
	}
	if value, ok := requestHeader(head, "Not-A-Header"); ok {
		t.Errorf("a header the request does not send was read as %q", value)
	}
}

// requestHeader reads one header out of a rendered request head, so a capture can state what the
// request carries rather than what the test believed it carried.
func requestHeader(head, name string) (string, bool) {
	for _, line := range strings.Split(head, "\r\n") {
		if value, ok := strings.CutPrefix(line, name+": "); ok {
			return value, true
		}
	}
	return "", false
}

// modalText is every word the check's modal says, in reading order. The capture needs it because
// the instruction alone does not say whether an answer was refused.
func modalText(body string) string {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(body))
	if err != nil {
		return ""
	}
	var parts []string
	doc.Find(".anomaly-modal__title, .anomaly-modal__description, .anomaly-modal__instructions").
		Each(func(_ int, selection *goquery.Selection) {
			if text := cleanText(selection.Text()); text != "" {
				parts = append(parts, text)
			}
		})
	return strings.Join(parts, " / ")
}

// sameTiles reports whether two checks are the same puzzle: the squares are named by the hash of
// the picture they carry, so the same names are the same squares.
func sameTiles(a, b Challenge) bool {
	if len(a.Tiles) != len(b.Tiles) || len(a.Tiles) == 0 {
		return false
	}
	left := make([]string, 0, len(a.Tiles))
	for _, tile := range a.Tiles {
		left = append(left, tile.Name)
	}
	right := make([]string, 0, len(b.Tiles))
	for _, tile := range b.Tiles {
		right = append(right, tile.Name)
	}
	sort.Strings(left)
	sort.Strings(right)
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

// parseURLOrFail parses a URL the test already holds as text.
func parseURLOrFail(t *testing.T, raw string) *url.URL {
	t.Helper()
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse %q: %v", raw, err)
	}
	return parsed
}
