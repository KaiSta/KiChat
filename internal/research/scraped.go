package research

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// Every scraped provider has the same three problems, so they share one policy for them.
//
// A burst from one client is the shape an HTML endpoint punishes — measured against DuckDuckGo's
// anti-bot interstitial, see §4 of documentation/RESEARCH.md — a refusal arrives as a page rather
// than as an error status, and asking again a few seconds later cannot work: the flag outlives the
// retry by minutes. The pacer in duckduckgo.go, the cooldown and the retry budget below are the
// answer to that, and the three scraped providers share one set of numbers rather than three
// slightly different guesses at them.
//
// What is *not* shared is the response handling: what a refusal looks like is each host's own, and
// pretending otherwise is how a check page gets reported as "no results".

// scrapePolicy is the pacing, gate, cooldown and retry policy one scraped provider runs on.
type scrapePolicy struct {
	// pacer spaces the requests and is shared by every caller of one provider: that is what
	// turns a round of parallel tool calls into a queue instead of a burst.
	pacer *scrapePacer
	// gate holds one search at a time, so a round of parallel calls is answered in sequence
	// rather than interleaved.
	gate chan struct{}
	// cooldown is how long the provider stays silent after a refusal, and blockedUntil is when
	// that silence ends. It is shared by every caller: a search that arrives during the pause is
	// answered without a request, so the chain can fall through to the next provider at once.
	cooldown     time.Duration
	mu           sync.Mutex
	blockedUntil time.Time

	// The retry policy lives on the struct rather than in the constants alone, so a test can make
	// a retry instantaneous instead of a second of sleeping.
	attempts  int
	retryBase time.Duration
	budget    time.Duration
	jitter    func(time.Duration) time.Duration
}

// newScrapePolicy builds the policy every scraped provider starts with.
func newScrapePolicy() *scrapePolicy {
	return &scrapePolicy{
		pacer:     newScrapePacer(scrapeBaseGap, scrapeMaxGap),
		gate:      make(chan struct{}, 1),
		cooldown:  scrapeCooldown,
		attempts:  scrapeAttempts,
		retryBase: scrapeRetryBase,
		budget:    scrapeSearchBudget,
		jitter:    scrapeJitter,
	}
}

// coolingDown reports how much of the post-refusal pause is left, and clears it once it is over.
func (p *scrapePolicy) coolingDown() time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.blockedUntil.IsZero() {
		return 0
	}
	if remaining := time.Until(p.blockedUntil); remaining > 0 {
		return remaining
	}
	p.blockedUntil = time.Time{}
	return 0
}

// coolDown starts the pause. It is started by the refusal itself rather than by giving up, so a
// round of parallel searches all see it.
func (p *scrapePolicy) coolDown() {
	if p.cooldown <= 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.blockedUntil = time.Now().Add(p.cooldown)
}

// clearCooldown ends the pause early: the host took an answer to its check, so the reason for the
// silence is gone.
func (p *scrapePolicy) clearCooldown() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.blockedUntil = time.Time{}
}

// enter claims the provider for one search, or reports that the line is too long to stand in.
//
// The wait is bounded like the pacer's, for the same reason: a turn spent queueing behind a search
// that is itself waiting out a refusal learns nothing the queue could not have said immediately.
func (p *scrapePolicy) enter(ctx context.Context) (func(), error) {
	if p.gate == nil {
		return func() {}, nil
	}
	timer := time.NewTimer(scrapeMaxWait)
	defer timer.Stop()
	select {
	case p.gate <- struct{}{}:
		return func() { <-p.gate }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return nil, errScrapeBusy
	}
}

// retryDelay is the wait before attempt n: doubling from the base, capped, and spread by the
// jitter that keeps two searches refused in the same round from retrying in lockstep.
func (p *scrapePolicy) retryDelay(attempt int) time.Duration {
	delay := p.retryBase
	for i := 1; i < attempt && delay > 0 && delay < scrapeRetryMax; i++ {
		delay *= 2
	}
	if delay > scrapeRetryMax {
		delay = scrapeRetryMax
	}
	if p.jitter == nil {
		return delay
	}
	return p.jitter(delay)
}

// run performs one search under the policy: the gate, the pacing, the retries that can clear by
// themselves, and the pause a refusal earns. once asks the host and answers either results, an
// empty list (parsed, but nothing found) or an error; classifying a refusal as ErrBlocked is
// once's job, because only it knows what the host's check page looks like. It is called once per
// attempt and takes one pacing slot per attempt; a provider that fires a second request inside
// one attempt (DuckDuckGo asks its lite layout when the html one came back empty) waits for that
// one itself, so the gap is between requests rather than between attempts.
//
// name is the provider as a reader sees it, so the sentences this writes name the host that
// refused rather than a package identifier.
func (p *scrapePolicy) run(ctx context.Context, lang, name string, once func(context.Context) ([]SearchResult, error)) ([]SearchResult, error) {
	// Asked before the gate, because the point of the pause is that nobody queues behind a host
	// that has just refused this client.
	if remaining := p.coolingDown(); remaining > 0 {
		return nil, scrapeCoolingErr(lang, name, remaining)
	}
	release, err := p.enter(ctx)
	if err != nil {
		if errors.Is(err, errScrapeBusy) {
			return nil, scrapeBusyErr(lang, name)
		}
		return nil, err
	}
	defer release()

	// A search that waited its turn may have queued behind the refusal that began the pause.
	if remaining := p.coolingDown(); remaining > 0 {
		return nil, scrapeCoolingErr(lang, name, remaining)
	}

	searchCtx := ctx
	if p.budget > 0 {
		var cancel context.CancelFunc
		searchCtx, cancel = context.WithTimeout(ctx, p.budget)
		defer cancel()
	}

	var lastErr error
	for attempt := 1; attempt <= p.attempts; attempt++ {
		// Another search may have been refused while this one was between attempts.
		if remaining := p.coolingDown(); remaining > 0 {
			lastErr = scrapeCoolingErr(lang, name, remaining)
			break
		}
		if attempt > 1 {
			if err := sleepContext(searchCtx, p.retryDelay(attempt-1)); err != nil {
				break
			}
		}
		// The request is spaced from the previous one by the pacer, and the slot is taken
		// here rather than when it was asked for, so a refusal another caller earned during
		// the sleep above is waited out as well.
		if err := p.pacer.Wait(searchCtx); err != nil {
			lastErr = err
			break
		}
		results, err := once(searchCtx)
		if err == nil && len(results) > 0 {
			p.pacer.Succeeded()
			return results, nil
		}
		if err == nil {
			err = scrapeNoResultsErr(lang, name)
		}
		lastErr = err
		if errors.Is(err, ErrBlocked) {
			// The refusal is the host's own pacing signal: the gap grows, and nothing is asked
			// again until the pause is over. Asking sooner cannot work — the flag outlives it by
			// minutes — and costs the turn the time it takes to learn that again.
			p.pacer.Blocked()
			p.coolDown()
			break
		}
		if errors.Is(err, errScrapeBusy) || !scrapeRetryable(err) {
			break
		}
	}

	// The caller's own context is the one failure that must reach the chain as a cancellation: a
	// turn being stopped is not evidence about the provider.
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	switch {
	case errors.Is(lastErr, errScrapeBusy):
		return nil, scrapeBusyErr(lang, name)
	case errors.Is(lastErr, context.DeadlineExceeded):
		return nil, scrapeTimeoutErr(lang, name)
	case lastErr == nil:
		return nil, scrapeNoResultsErr(lang, name)
	}
	return nil, lastErr
}

// errScrapeBusy is the pacer declining to wait for a slot: the next one is further away than one
// search may spend. Nothing was asked of the host, so it is a throttle rather than a refusal.
var errScrapeBusy = errors.New("research: no free slot within the wait")

// scrapeBusyErr is the pacer declining to wait for a slot: ErrRateLimited, because retrying in a
// moment is worth it and a chain with another provider should fall through to it now.
func scrapeBusyErr(lang, name string) error {
	busy := text(lang,
		"zu viele %s-Anfragen gleichzeitig – kurz warten und erneut versuchen",
		"too many %s requests at once — wait a moment and try again")
	return fmt.Errorf("%w: "+busy, ErrRateLimited, name)
}

// scrapeCoolingErr refuses a search that was not sent, because the provider is in its pause.
func scrapeCoolingErr(lang, name string, remaining time.Duration) error {
	paused := text(lang,
		"%s nimmt nach einer Bot-Prüfung noch %s lang keine Anfragen an",
		"%s is paused after a bot check for another %s")
	return fmt.Errorf("%w: "+paused, ErrRateLimited, name, remaining.Round(time.Second))
}

// scrapeTimeoutErr is a search that ran out of its own budget rather than out of attempts.
func scrapeTimeoutErr(lang, name string) error {
	timedOut := text(lang, "%s hat nicht rechtzeitig geantwortet", "%s did not answer in time")
	return fmt.Errorf("%w: "+timedOut, ErrRateLimited, name)
}

// scrapeNoResultsErr is a page that parsed but carried no hit: either the query really has none,
// or the layout drifted. Both look identical from outside, and the sentence says so rather than
// sending the reader looking for a network fault.
func scrapeNoResultsErr(lang, name string) error {
	return errors.New(text(lang,
		"%s: keine Ergebnisse gefunden (Layout möglicherweise geändert)",
		"%s: no results found (the layout may have changed)"))
}
