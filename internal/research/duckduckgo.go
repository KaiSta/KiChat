package research

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/PuerkitoBio/goquery"
)

// DuckDuckGo has no official web-search API. This provider scrapes the
// no-JavaScript HTML endpoints, which is inherently fragile: the selectors below
// are covered by fixture tests so layout drift is caught immediately, and the
// lite endpoint is tried as a second shape. What is not a layout change is the
// anti-bot interstitial, which is reported as what it is.
//
// Requests go out as a browser (browserclient.go) because that is what the host judges: measured
// on 2026-11-03, the same query from the same machine was answered with the interstitial over
// net/http and with ten results over a Chrome handshake, in the same minute.
const (
	ddgHTMLEndpoint = "https://html.duckduckgo.com/html/"
	ddgLiteEndpoint = "https://lite.duckduckgo.com/lite/"
)

// ddgChallengeMarkers are strings only the interstitial carries: the challenge
// script, its form and its modal. They are what a block is detected by, because
// neither the status nor an empty parse can tell it apart from a real answer —
// measured on 2026-10-08, a host DuckDuckGo did not trust was answered with HTTP
// 202 (not an error status) and a page with no result nodes at all, which is
// exactly what a genuine zero-result page looks like from the outside.
var ddgChallengeMarkers = []string{"anomaly.js", "challenge-form", "anomaly-modal"}

// ddgBlockedErr is returned when the interstitial is served instead of results.
// It names the reason and the way out: "no results" would send the reader
// looking for a selector bug in a page that was never served.
//
// A function rather than a var because it is a sentence: the language is the caller's, and a
// package-level error would freeze whichever language was current when the package loaded.
func ddgBlockedErr(lang string) error {
	return fmt.Errorf("%w: %s", ErrBlocked, text(lang,
		"DuckDuckGo verlangt eine Bot-Prüfung (Captcha) statt Suchergebnissen – im Browser "+
			"lösen oder einen anderen Suchanbieter konfigurieren; weitere Anfragen werden für "+
			"einige Minuten übersprungen",
		"DuckDuckGo served a bot check (captcha) instead of results — solve it in a browser, "+
			"or configure another search provider; further requests are skipped for a few minutes"))
}

// ddgAnswerRefusedErr is the refusal of an answer the host did not accept: it drew another check
// instead of results. It deliberately does not repeat ddgBlockedErr's advice — the reader has just
// answered inside the window — and nothing is paused behind it, because the next thing they do is
// tick the new squares.
func ddgAnswerRefusedErr(lang string) error {
	return fmt.Errorf("%w: %s", ErrBlocked, text(lang,
		"DuckDuckGo hat die Antwort nicht angenommen – bitte die Kästchen der neuen Prüfung "+
			"markieren und wieder senden",
		"DuckDuckGo did not accept that answer — tick the squares of the new check and send it "+
			"again"))
}

// isDDGChallenge reports whether a response body is the interstitial rather than
// a page of results.
func isDDGChallenge(body string) bool {
	for _, marker := range ddgChallengeMarkers {
		if strings.Contains(body, marker) {
			return true
		}
	}
	return false
}

// Challenge is DuckDuckGo's bot check: the form the answer is posted to and the tiles to tick.
//
// Only the part the window draws is tagged for the bridge. The action and the form's own hidden
// fields stay on this side: the answer is posted from the pending copy, so the window never holds
// the address the token goes to and cannot be talked into sending it elsewhere.
type Challenge struct {
	Query       string            `json:"query"`
	Instruction string            `json:"instruction"`
	Tiles       []Tile            `json:"tiles"`
	Action      string            `json:"-"`
	Fields      map[string]string `json:"-"`
	// Page is the search page the check was served on. The answer is posted as that page would
	// post it — Origin, Referer and fetch metadata — so the post is the hop a browser makes and
	// not a claim to come from the site itself.
	Page string `json:"-"`
	// Lang words this package's failure of the answer, in the window's language. Untagged: the
	// window knows its own.
	Lang string `json:"-"`
	// WireLang is the language the check's requests go out with: the search-language setting the
	// refused search itself used, so the squares and the answer carry the same Accept-Language as
	// the search that earned the check. Untagged: the window never fetches a tile.
	WireLang string `json:"-"`
}

// Tile is one square of the check: the checkbox the answer posts and the picture it names. The
// address stays on this side too — the window asks for a tile by name.
type Tile struct {
	Name string `json:"name"`
	URL  string `json:"-"`
}

// ErrNoChallenge means there is no check left to act on: it was answered, the window dismissed it,
// or the app was restarted.
var ErrNoChallenge = errors.New("research: no pending DuckDuckGo check")

// parseDDGChallenge reads the check out of the interstitial. base is the page it was served from:
// the tiles are named by paths relative to it, so an address is only resolvable with the page in
// hand.
//
// The markup is the endpoint's own and undocumented, so the parse leans on what identifies itself.
// Measured on 2026-11-22: the answer form is `#challenge-form` — the page also carries `#img-form`,
// the frame target the answer is posted from, which must not be mistaken for it — and each square
// is a checkbox named `image-check_<hash>` whose picture is
// `../assets/anomaly/images/challenge/<hash>.jpg`, the same hash in both. Tiles are therefore
// paired by hash and never by position. The `form.challenge-form` class is kept as a second
// selector because the lite endpoint's interstitial has not been captured yet.
func parseDDGChallenge(body, query, lang, base string) (Challenge, bool) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(body))
	if err != nil {
		return Challenge{}, false
	}
	form := doc.Find("form#challenge-form, form.challenge-form").First()
	action, ok := form.Attr("action")
	if !ok || strings.TrimSpace(action) == "" {
		return Challenge{}, false
	}
	challenge := Challenge{
		Query:       query,
		Action:      absoluteDDGURL(action, base),
		Page:        base,
		Instruction: cleanText(doc.Find(".anomaly-modal__instructions").First().Text()),
		Fields:      map[string]string{},
		Lang:        lang,
	}
	// Hidden inputs are carried back untouched: the form's own token is what makes the answer
	// valid, and inventing it here would be guessing at an undocumented field.
	form.Find("input[type=hidden]").Each(func(_ int, input *goquery.Selection) {
		name, _ := input.Attr("name")
		value, _ := input.Attr("value")
		if name != "" {
			challenge.Fields[name] = value
		}
	})
	images := make([]string, 0, len(challenge.Tiles))
	form.Find("img.anomaly-modal__image").Each(func(_ int, image *goquery.Selection) {
		if src, ok := image.Attr("src"); ok && src != "" {
			images = append(images, absoluteDDGURL(src, base))
		}
	})
	form.Find("input.anomaly-modal__check").Each(func(_ int, input *goquery.Selection) {
		name, _ := input.Attr("name")
		if name == "" {
			return
		}
		hash := strings.TrimPrefix(name, "image-check_")
		tile := Tile{Name: name}
		for _, src := range images {
			if strings.Contains(src, hash) {
				tile.URL = src
				break
			}
		}
		challenge.Tiles = append(challenge.Tiles, tile)
	})
	if len(challenge.Tiles) == 0 {
		return Challenge{}, false
	}
	return challenge, true
}

// absoluteDDGURL resolves a URL the interstitial carries against the page it was served from:
// protocol-relative (`//duckduckgo.com/anomaly.js…`), root-relative and relative to the page
// (`../assets/anomaly/images/challenge/<hash>.jpg`). An already absolute URL is returned as it is,
// and so is everything when the page itself is not known.
func absoluteDDGURL(raw, base string) string {
	raw = strings.TrimSpace(raw)
	page, err := url.Parse(base)
	if raw == "" || err != nil || !page.IsAbs() {
		return raw
	}
	ref, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	return page.ResolveReference(ref).String()
}

// pendingChallenge is the check the last refused search was answered with, kept so the window can
// show it. It is package-level for the same reason the cookie jar is: the chain rebuilds its
// providers whenever a setting is saved, and a check the reader is looking at must not vanish
// because they moved a slider.
//
// Every store puts a fresh Challenge in and nothing mutates one in place, so a reader's copy is a
// snapshot and the pointer swap is the whole of the synchronisation.
var pendingChallenge atomic.Pointer[Challenge]

// rememberChallenge stores a check for the window.
func rememberChallenge(challenge Challenge) { pendingChallenge.Store(&challenge) }

// PendingChallenge reports the check a search was last refused with, and whether there is one.
func PendingChallenge() (Challenge, bool) {
	stored := pendingChallenge.Load()
	if stored == nil {
		return Challenge{}, false
	}
	return *stored, true
}

// ClearPendingChallenge forgets the check: it was answered, or the window dismissed it.
func ClearPendingChallenge() { pendingChallenge.Store(nil) }

// Pacing and retry policy for the scraped provider.
//
// A round of parallel search_web calls is a burst from one client, and a burst is the shape
// DuckDuckGo answers with its anti-bot interstitial. Reported in use: of four searches started
// together, the first came back with results and the rest with the challenge. The numbers
// below are the answer to that, and they are conservative on purpose — a scrape is punished
// far earlier than a documented API call.
const (
	// scrapeBaseGap is the gap between two requests: 0.5 per second, half of Brave's rate.
	scrapeBaseGap = 2 * time.Second
	// scrapeMaxGap is what the gap may grow to after a refusal. Beyond it a burst is cheaper to
	// answer from the other layout or from another provider than to keep queueing.
	scrapeMaxGap = 8 * time.Second
	// scrapeMaxWait is the longest one search waits for its slot before it reports a throttle
	// instead of queueing: a turn spent in a queue is a turn that never arrives.
	//
	// It has to hold two searches queued behind one refusal: the gap grows to 4 s on the first
	// and 8 s on the second, so the burst that starts together is served 8 s and 16 s out. The
	// old 10 s turned the second one away without asking the host at all — which is what "one of
	// two parallel searches always fails immediately" was. The ceiling stays well under
	// scrapeSearchBudget, so a queue still cannot outlast the search it belongs to.
	scrapeMaxWait = 20 * time.Second
	// scrapeAttempts is how many times one search asks before it reports the failure: one look,
	// then retries for a connection that dropped or a page that arrived empty.
	scrapeAttempts = 3
	// scrapeCooldown is how long the provider stops asking after the interstitial.
	//
	// Measured on 2026-11-03: refused at 22:19:30, and the first request that was answered
	// again went out at 22:22:46 — about three minutes, which agrees with the earlier reading
	// that the flag outlives 135 s. That is the point of the cooldown: a refusal is answered by
	// silence for minutes, not by asking again a few seconds later, which is what the retry
	// this replaces did. It also keeps a round of parallel searches from spending its turn on a
	// host that has already said no — the search fails at once and the chain can use another
	// provider.
	scrapeCooldown = 3 * time.Minute
	// scrapeRetryBase is the first retry delay: 1 s, doubling, capped at scrapeRetryMax.
	scrapeRetryBase = 1 * time.Second
	scrapeRetryMax  = 6 * time.Second
	// scrapeSearchBudget bounds one search end to end — attempts, backoff and pacing alike.
	scrapeSearchBudget = 30 * time.Second
)

// scrapePacer is the pacing a scraped provider needs beyond a fixed interval.
//
// A fixed gap cannot absorb a burst, because the requests in one are already spaced by it:
// what changes the host's mind is that the gap grows. So a refusal doubles the gap (up to
// scrapeMaxGap) and holds the next slot one whole gap into the future, and the first real answer
// puts both back. Every caller shares one pacer, which is what makes a round of parallel
// searches queue behind a refusal instead of all landing on a host that has just decided this
// machine is a bot.
type scrapePacer struct {
	mu   sync.Mutex
	base time.Duration
	max  time.Duration
	gap  time.Duration // the current gap between two requests
	next time.Time     // the earliest start of the next request
	// blocks counts consecutive refusals, which is what grows the gap; a success drops it.
	blocks int
}

func newScrapePacer(base, max time.Duration) *scrapePacer {
	return &scrapePacer{base: base, max: max, gap: base}
}

// Wait reserves the next slot and sleeps until it arrives. errScrapeBusy means the slot is
// further away than one search may wait — somebody was just refused, and queueing behind that
// would spend the turn to learn the same thing. A declined slot is not consumed: a caller that
// is turned away must not push everyone behind it further out, which is how a busy pacer used
// to keep making itself busier.
//
// The slot is claimed when the caller actually fires, not when it asks to: the sleep is
// followed by another look at the queue, because a refusal during it moves the cooldown and
// the caller has to wait that out. Booking at ask time made the cooldown apply to nobody who
// was already waiting — a burst of four reserved four slots two seconds apart and then fired
// three of them inside the cooldown the first refusal had just created, which is the same
// failure the pacer exists to prevent. Pinned by TestDDGPacerHoldsACallerThatIsAlreadyWaiting.
func (p *scrapePacer) Wait(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		p.mu.Lock()
		now := time.Now()
		start := p.next
		if start.Before(now) {
			start = now
		}
		if start.Sub(now) > scrapeMaxWait {
			p.mu.Unlock()
			return errScrapeBusy
		}
		if !start.After(now) {
			// The slot is free now: claim it and go.
			p.next = now.Add(p.gap)
			p.mu.Unlock()
			return nil
		}
		p.mu.Unlock()

		if err := sleepContext(ctx, time.Until(start)); err != nil {
			return err
		}
	}
}

// Blocked records a refusal: the gap doubles up to the ceiling, and no request goes out for
// one whole gap — whichever caller it belongs to.
//
// The first refusal doubles it too, which is the whole point: a refusal is the host saying the
// spacing that was fine a moment ago is not, so the next request has to be further out than
// the one that was refused rather than one base gap behind it. Leaving the first refusal at the
// base gap made the retry land as soon as the request it repeated, so a search refused once was
// refused again and gave up — the case two parallel searches hit every time.
func (p *scrapePacer) Blocked() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.blocks++
	p.gap = p.base
	for i := 0; i < p.blocks && p.gap < p.max; i++ {
		p.gap *= 2
	}
	if p.gap > p.max {
		p.gap = p.max
	}
	if hold := time.Now().Add(p.gap); p.next.Before(hold) {
		p.next = hold
	}
}

// Succeeded puts the pacing back to its base: a real answer means the host is not refusing this
// client, so staying slow after it would only cost time.
func (p *scrapePacer) Succeeded() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.blocks = 0
	p.gap = p.base
}

// sleepContext waits for d unless the context ends first, and answers the context's own error
// in that case. A zero or negative d is not a wait at all.
func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// scrapeJitter spreads a retry delay by up to a fifth either way, so two searches refused in the
// same round do not come back in lockstep and draw a second refusal together.
func scrapeJitter(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	spread := float64(d) * 0.2
	return d + time.Duration((rand.Float64()*2-1)*spread)
}

// scrapeRetryable reports whether asking again can plausibly change the answer. A refusal, a
// throttle, a server fault and a dropped connection all can clear by themselves, and an empty
// page can be the tail of a burst; a 4xx is the request being wrong.
func scrapeRetryable(err error) bool {
	var httpErr *httpError
	if errors.As(err, &httpErr) {
		return httpErr.StatusCode == http.StatusTooManyRequests || httpErr.StatusCode >= 500
	}
	return true
}

// DuckDuckGoProvider scrapes DuckDuckGo's HTML search results.
type DuckDuckGoProvider struct {
	Endpoint string
	LiteURL  string
	// policy is the gate, the pacing, the cooldown and the retry budget every scraped provider
	// runs on; the measurements behind its numbers are in scraped.go.
	policy *scrapePolicy
	// onChallenge is called when a refusal carries a check the reader can answer, so the window
	// can open on it. Nil means nobody is listening, which is the case in tests.
	onChallenge func(Challenge)
	// client is the browser identity the requests go out as. It matters more than the
	// request does: measured on 2026-11-03, the same query from the same machine was answered
	// with the anti-bot interstitial over net/http and with ten results over this client.
	client *browserClient
}

// NewDuckDuckGoProvider builds the provider. Endpoints are overridable for tests.
func NewDuckDuckGoProvider(endpoint string) *DuckDuckGoProvider {
	if endpoint == "" {
		endpoint = ddgHTMLEndpoint
	}
	return &DuckDuckGoProvider{
		Endpoint: endpoint,
		LiteURL:  ddgLiteEndpoint,
		policy:   newScrapePolicy(),
		client:   newBrowserClient(chromeWindows),
	}
}

func (d *DuckDuckGoProvider) Name() string { return "duckduckgo" }

// Available stays true during the cooldown: the provider is configured and usable, it is this
// client that the host has just refused for a few minutes. Reporting it as unconfigured would
// send the reader to a settings page that has nothing to fix, so the pause is reported by the
// search itself, with the time left.
func (d *DuckDuckGoProvider) Available() bool   { return true }
func (d *DuckDuckGoProvider) RequiresKey() bool { return false }

// Search asks DuckDuckGo for one query under the shared scrape policy: the gate, the pacing, the
// cooldown and the retry budget all live there. What stays here is what only this host does — the
// two layouts, the interstitial, and the check a reader can answer.
func (d *DuckDuckGoProvider) Search(ctx context.Context, req SearchRequest) ([]SearchResult, error) {
	return d.policy.run(ctx, req.Lang, "DuckDuckGo", func(ctx context.Context) ([]SearchResult, error) {
		return d.searchOnce(ctx, req)
	})
}

// offer keeps a solvable check for the window and tells whoever is listening. Both are needed:
// the store is what the bridge reads, the hook is what opens the dialog without the window having
// to poll for one.
func (d *DuckDuckGoProvider) offer(challenge Challenge) {
	rememberChallenge(challenge)
	if d.onChallenge != nil {
		d.onChallenge(challenge)
	}
}

// SolveChallenge answers the pending bot check with the tiles the reader ticked and returns the
// results the answer redirects to.
//
// The answer has to leave over the identity the check was issued to — same ClientHello, same
// address, and the cookies the interstitial set — which is why it is posted here rather than
// opened in a browser: a browser's clearance belongs to that browser, and a second client proving
// itself says nothing about this one.
//
// It is posted as the search page would post it, Origin, Referer and fetch metadata included. Those
// headers are part of what the host judges: an answer that claims to come from duckduckgo.com when
// no browser makes that hop is an answer that looks automated.
func (d *DuckDuckGoProvider) SolveChallenge(ctx context.Context, selections []string) ([]SearchResult, error) {
	challenge, ok := PendingChallenge()
	if !ok {
		return nil, ErrNoChallenge
	}
	lang := challenge.Lang
	if lang == "" {
		lang = defaultLang("")
	}
	// The requests go out in the search's language, not the window's: the answer is judged with
	// the session that produced the check, and one Accept-Language for the search, the squares and
	// the answer is part of that session. lang stays the wording the reader sees.
	wire := challenge.WireLang
	if wire == "" {
		wire = defaultLang("")
	}
	target, ok := parseHTTPS(challenge.Action)
	if !ok {
		return nil, errors.New(text(lang,
			"keine gültige DuckDuckGo-Prüfung – bitte die Suche wiederholen",
			"not a valid DuckDuckGo check — please run the search again"))
	}
	form := url.Values{}
	for name, value := range challenge.Fields {
		form.Set(name, value)
	}
	for _, name := range selections {
		if name != "" {
			form.Set(name, "on")
		}
	}

	answerCtx := ctx
	if d.policy.budget > 0 {
		var cancel context.CancelFunc
		answerCtx, cancel = context.WithTimeout(ctx, d.policy.budget)
		defer cancel()
	}
	var from *url.URL
	if challenge.Page != "" {
		if page, err := url.Parse(challenge.Page); err == nil {
			from = page
		}
	}
	// The head is rendered before the answer leaves: the record states what the request really
	// sent, and the reply's cookies are in the jar by the time it comes back.
	head := d.client.requestText(target, form, wire, from)
	resp, posted, err := d.client.postFormFollowTraced(answerCtx, challenge.Action, form, wire, from)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	reply := string(body)
	// A refused answer can arrive after a redirect, so the action URL is not necessarily the page
	// that was served: relative actions and squares in the reply resolve against the page itself.
	base := challenge.Action
	if resp.Request != nil && resp.Request.URL != nil {
		base = resp.Request.URL.String()
	}
	next, nextOK := parseDDGChallenge(reply, challenge.Query, lang, base)
	isCheck := isDDGChallenge(reply)
	// The record is taken before the reply is judged. A refusal is the one outcome this app cannot
	// see afterwards, and what explains it is the request that carried the answer together with the
	// page that came back — so both are written down, whether the answer was taken or not.
	recordAnswer(AnswerRecord{
		Query:    challenge.Query,
		Status:   posted.Status,
		Location: posted.Location,
		Reply:    body,
		Summary: answerDetail{
			challenge: challenge,
			head:      head,
			posted:    posted,
			page:      resp,
			reply:     reply,
			next:      next,
			nextOK:    nextOK,
			isCheck:   isCheck,
		}.summary(),
	})
	if isCheck {
		// A refused answer draws another check; it replaces the one on screen rather than
		// leaving the reader ticking tiles over a verdict that has already been given. It is
		// answered in the same language the first one was.
		if !nextOK {
			// The reply is a check this app cannot read: there is no new grid to tick, so the
			// answered one is forgotten instead of staying pending, and ErrNoChallenge sends the
			// reader back to the search (the bridge words that as this check being gone).
			ClearPendingChallenge()
			return nil, ErrNoChallenge
		}
		next.WireLang = wire
		d.offer(next)
		return nil, ddgAnswerRefusedErr(lang)
	}
	results, parseErr := parseDDGHtml(reply, 0)
	if parseErr != nil || len(results) == 0 {
		if lite, liteErr := parseDDGLite(reply, 0); liteErr == nil && len(lite) > 0 {
			results = lite
		} else {
			results = nil
		}
	}
	if len(results) == 0 {
		if resp.StatusCode != http.StatusOK {
			return nil, &httpError{StatusCode: resp.StatusCode, Status: resp.Status, Provider: "duckduckgo"}
		}
		return nil, errors.New(text(lang,
			"DuckDuckGo hat die Antwort angenommen, aber keine Ergebnisse geliefert – bitte die Suche wiederholen",
			"DuckDuckGo accepted the answer but returned no results — please run the search again"))
	}
	d.policy.clearCooldown()
	d.policy.pacer.Succeeded()
	ClearPendingChallenge()
	return results, nil
}

// parseHTTPS reads an address out of a check and answers whether this client may use it. The
// client carries the identity's cookies, so anything but https would hand them to the network in
// clear. The host is deliberately not checked: the address comes from the host's own page, which
// already knows the query it was asked, and an allowlist over markup this app does not control
// only breaks the day a tile moves to a CDN.
func parseHTTPS(raw string) (*url.URL, bool) {
	target, err := url.Parse(raw)
	if err != nil || target.Scheme != "https" {
		return nil, false
	}
	return target, true
}

// fetchTile downloads one tile of the pending check, by the name the window shows. A name the
// check does not have answers ErrNoChallenge, so the dialog and the check stay in step without
// the window ever holding an address.
func (d *DuckDuckGoProvider) fetchTile(ctx context.Context, name string) ([]byte, string, error) {
	challenge, ok := PendingChallenge()
	if !ok {
		return nil, "", ErrNoChallenge
	}
	var tileURL string
	for _, tile := range challenge.Tiles {
		if tile.Name == name {
			tileURL = tile.URL
			break
		}
	}
	target, ok := parseHTTPS(tileURL)
	if !ok {
		return nil, "", ErrNoChallenge
	}
	// The square is a picture on the page that served the check, fetched as that page fetches it:
	// its own address as the Referer and an image request, never a navigation. The answer is judged
	// with the session that produced it, and nine document navigations to .jpg files is not a
	// session any reader has. The wire language the check was issued in — the search's own
	// Accept-Language — is passed on, and an unset one is answered by acceptLanguage, which is
	// where the default already lives.
	var page *url.URL
	if parsed, err := url.Parse(challenge.Page); err == nil {
		page = parsed
	}
	resp, err := d.client.getImage(ctx, target, challenge.WireLang, page)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", &httpError{StatusCode: resp.StatusCode, Status: resp.Status, Provider: "duckduckgo"}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, "", err
	}
	return body, resp.Header.Get("Content-Type"), nil
}

// searchOnce asks both layouts, the html one (paced by the policy) and then the lite one (paced
// here, because it is a second request inside one attempt). The first refusal ends it: the check
// is handed out per client rather than per layout, so the second shape cannot succeed where the
// first was refused, and the pacing it would wait out is time the turn does not have. The same
// reasoning one step later keeps a lite refusal whole instead of nesting it under whichever other
// failure came first — it explains itself better on its own.
func (d *DuckDuckGoProvider) searchOnce(ctx context.Context, req SearchRequest) ([]SearchResult, error) {
	results, err := d.searchHTML(ctx, req)
	if err == nil && len(results) > 0 {
		return results, nil
	}
	htmlErr := err
	if errors.Is(htmlErr, ErrBlocked) {
		return nil, htmlErr
	}

	if err := d.policy.pacer.Wait(ctx); err != nil {
		return nil, err
	}
	liteResults, liteErr := d.searchLite(ctx, req)
	if liteErr == nil && len(liteResults) > 0 {
		return liteResults, nil
	}
	if errors.Is(liteErr, ErrBlocked) {
		return nil, liteErr
	}
	switch {
	case htmlErr != nil && liteErr != nil:
		return nil, fmt.Errorf(text(req.Lang, "duckduckgo: html: %v; lite: %v",
			"duckduckgo: html: %v; lite: %v"), htmlErr, liteErr)
	case liteErr != nil:
		return nil, fmt.Errorf(text(req.Lang, "duckduckgo lite: %w", "duckduckgo lite: %w"), liteErr)
	case htmlErr != nil:
		return nil, htmlErr
	default:
		// Neither layout carried a hit. Not an error: the policy words that for the reader, so
		// the scraped providers cannot drift apart on it.
		return nil, nil
	}
}

func (d *DuckDuckGoProvider) searchHTML(ctx context.Context, req SearchRequest) ([]SearchResult, error) {
	// The fields are the ones the endpoint's own form posts: q, the empty page cursor b and
	// the region l. kl is not a field of this form at all — it is the setting the site stores
	// in a cookie for duckduckgo.com, and a submitted form carrying it is a form no browser
	// sends.
	form := url.Values{}
	form.Set("q", req.Query)
	form.Set("b", "")
	if region := ddgRegion(req); region != "" {
		form.Set("l", region)
	}
	if req.Freshness != "" {
		if df := ddgFreshness(req.Freshness); df != "" {
			form.Set("df", df)
		}
	}

	// POST is the more reliable form for this endpoint; some networks block the
	// GET variant.
	resp, err := d.client.postForm(ctx, d.Endpoint, form, req.SearchLang)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted {
		return nil, &httpError{StatusCode: resp.StatusCode, Status: resp.Status, Provider: "duckduckgo"}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if isDDGChallenge(string(body)) {
		return nil, d.refusal(string(body), req, d.Endpoint)
	}
	return parseDDGHtml(string(body), req.Count)
}

// parseDDGHtml extracts results from the html.duckduckgo.com markup.
func parseDDGHtml(body string, limit int) ([]SearchResult, error) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	out := []SearchResult{}
	doc.Find("div.result, div.web-result").EachWithBreak(func(_ int, sel *goquery.Selection) bool {
		if hasClass(sel, "result--ad") || hasClass(sel, "result--ad--small") {
			return true
		}
		link := sel.Find("a.result__a").First()
		if link.Length() == 0 {
			return true
		}
		href, _ := link.Attr("href")
		target := unwrapDDGLink(href)
		title := cleanText(link.Text())
		if target == "" || title == "" {
			return true
		}
		snippet := cleanText(sel.Find(".result__snippet").First().Text())
		out = append(out, SearchResult{
			Title:    title,
			URL:      normaliseURL(target),
			Snippet:  snippet,
			Provider: "duckduckgo",
		})
		if limit > 0 && len(out) >= limit {
			return false
		}
		return true
	})

	out = dedupeResults(out)
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func (d *DuckDuckGoProvider) searchLite(ctx context.Context, req SearchRequest) ([]SearchResult, error) {
	// The lite page's form posts the query alone; the region and freshness fields belong to
	// the html endpoint and are not read here.
	form := url.Values{}
	form.Set("q", req.Query)

	resp, err := d.client.postForm(ctx, d.LiteURL, form, req.SearchLang)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted {
		return nil, &httpError{StatusCode: resp.StatusCode, Status: resp.Status, Provider: "duckduckgo-lite"}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if isDDGChallenge(string(body)) {
		return nil, d.refusal(string(body), req, d.LiteURL)
	}
	return parseDDGLite(string(body), req.Count)
}

// refusal answers an interstitial: the check goes to the window and to the pending store when it
// parses, and the error is the refusal either way. It is not carried inside the error because
// nothing downstream reads it from there — the refusal only has to stay ErrBlocked so pacing and
// fall-through are unchanged.
func (d *DuckDuckGoProvider) refusal(body string, req SearchRequest, base string) error {
	if challenge, ok := parseDDGChallenge(body, req.Query, req.Lang, base); ok {
		// The check's requests go out as the refused search went: its search-language setting,
		// not the window's language, which only words the failure here.
		challenge.WireLang = defaultLang(req.SearchLang)
		d.offer(challenge)
	}
	return ddgBlockedErr(req.Lang)
}

// parseDDGLite extracts results from the lite endpoint's table markup.
func parseDDGLite(body string, limit int) ([]SearchResult, error) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	out := []SearchResult{}
	doc.Find("a.result-link").EachWithBreak(func(_ int, link *goquery.Selection) bool {
		href, _ := link.Attr("href")
		target := unwrapDDGLink(href)
		title := cleanText(link.Text())
		if target == "" || title == "" {
			return true
		}
		// The snippet lives in the following table row in the lite layout, but
		// older variants nest it next to the link, so both are tried.
		snippet := cleanText(link.Closest("tr").NextAll().Find(".result-snippet").First().Text())
		if snippet == "" {
			snippet = cleanText(link.Parent().Find(".result-snippet").First().Text())
		}
		if snippet == "" {
			snippet = cleanText(link.Closest("td").NextAllFiltered("td").First().Text())
		}
		out = append(out, SearchResult{
			Title:    title,
			URL:      normaliseURL(target),
			Snippet:  snippet,
			Provider: "duckduckgo-lite",
		})
		if limit > 0 && len(out) >= limit {
			return false
		}
		return true
	})
	out = dedupeResults(out)
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// ddgRegion renders the l parameter: the country and language, lower case, hyphenated, the
// form the endpoint's own region selector submits (de-de). An empty country leaves it out
// rather than guessing one, since the host then applies the request's own default.
func ddgRegion(req SearchRequest) string {
	if req.Country == "" {
		return ""
	}
	return strings.ToLower(req.Country) + "-" + defaultLang(req.SearchLang)
}

// unwrapDDGLink reverses DuckDuckGo's /l/?uddg= redirect wrapper.
func unwrapDDGLink(href string) string {
	if href == "" {
		return ""
	}
	if strings.HasPrefix(href, "//") {
		href = "https:" + href
	}
	parsed, err := url.Parse(href)
	if err != nil {
		return href
	}
	if uddg := parsed.Query().Get("uddg"); uddg != "" {
		if decoded, err := url.QueryUnescape(uddg); err == nil {
			return decoded
		}
		return uddg
	}
	if parsed.Host == "" && strings.HasPrefix(href, "/") {
		return "https://duckduckgo.com" + href
	}
	return href
}

func hasClass(sel *goquery.Selection, class string) bool {
	attr, _ := sel.Attr("class")
	for _, c := range strings.Fields(attr) {
		if c == class {
			return true
		}
	}
	return false
}

func defaultLang(lang string) string {
	if lang == "" {
		return "de"
	}
	return lang
}

// ddgFreshness maps our freshness tokens onto DuckDuckGo's df parameter.
func ddgFreshness(f string) string {
	switch f {
	case "pd":
		return "d"
	case "pw":
		return "w"
	case "pm":
		return "m"
	case "py":
		return "y"
	default:
		return ""
	}
}
