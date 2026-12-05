package browser

import (
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/mxschmitt/playwright-go"
)

// This file holds the pool's engine recovery: the disconnect handling that
// drops a lost engine and its contexts, and the probe that marks an engine
// unresponsive and, while it is, reprobes it on a timer.

// engineHealth is one launched browser's probe state. The pool lock guards
// it. It belongs to the browser, not its browser type, and goes with it when
// the engine is lost or the pool stops.
type engineHealth struct {
	// streak is the failed-probe streak: the consecutive failed probes since
	// the engine last answered. An engine with a streak is unresponsive. A
	// probe that answers, or a context creation that succeeds, ends it.
	streak int
	// since is when the streak's first probe failed.
	since time.Time
	// probing is set from a probe's start until its result.
	probing bool
	// outstanding is set while a probe's context creation has not returned.
	// It can outlast the probe that made it, which stops waiting at
	// probeTimeout. Unlike the other fields it is not guarded by p.mu.
	outstanding atomic.Bool
	// reprobe starts the next probe while the engine is unresponsive.
	reprobe *time.Timer
}

// unresponsive reports whether the engine is marked unresponsive.
func (h *engineHealth) unresponsive() bool {
	return h != nil && h.streak > 0
}

// stopReprobe cancels a pending reprobe.
func (h *engineHealth) stopReprobe() {
	if h != nil && h.reprobe != nil {
		h.reprobe.Stop()
		h.reprobe = nil
	}
}

// SetContextsLostHandler registers the handler told of the contexts a lost
// engine took with it.
func (p *browserPool) SetContextsLostHandler(handler ContextsLostHandler) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lostHandler = handler
}

// CheckContext reports, and forgets, a lost context the lost handler did not
// drop.
func (p *browserPool) CheckContext(browserContext playwright.BrowserContext) error {
	p.lostMu.Lock()
	defer p.lostMu.Unlock()
	if _, ok := p.lost[browserContext]; ok {
		delete(p.lost, browserContext)
		return ErrEngineLost
	}
	return nil
}

// forgetLost drops browserContext from the lost set, once it is closed.
func (p *browserPool) forgetLost(browserContext playwright.BrowserContext) {
	p.lostMu.Lock()
	defer p.lostMu.Unlock()
	delete(p.lost, browserContext)
}

// ProbeFailure is one unresponsive engine's failed-probe streak.
type ProbeFailure struct {
	// Streak is the number of consecutive probes the engine has failed since
	// it last answered. It is at least 1.
	Streak int
	// Since is when the streak's first probe failed.
	Since time.Time
}

// ProbeFailures reports the failed-probe streak of each unresponsive engine
// from the latest published snapshot.
func (p *browserPool) ProbeFailures() map[BrowserType]ProbeFailure {
	failures := make(map[BrowserType]ProbeFailure)
	if snapshot := p.failures.Load(); snapshot != nil {
		for browserType, failure := range *snapshot {
			failures[browserType] = failure
		}
	}
	return failures
}

// Engines reports the status of each launched engine from the latest
// published snapshot.
func (p *browserPool) Engines() map[BrowserType]EngineStatus {
	engines := make(map[BrowserType]EngineStatus)
	if snapshot := p.engines.Load(); snapshot != nil {
		for browserType, status := range *snapshot {
			engines[browserType] = status
		}
	}
	return engines
}

// publishEnginesLocked publishes the engines' statuses for Engines and their
// failed-probe streaks for ProbeFailures. The caller holds p.mu and calls it
// after any change to p.browsers or an engine's streak.
func (p *browserPool) publishEnginesLocked() {
	engines := make(map[BrowserType]EngineStatus, len(p.browsers))
	failures := make(map[BrowserType]ProbeFailure)
	for browserType, browser := range p.browsers {
		status := EngineOK
		if h := p.health[browser]; h.unresponsive() {
			status = EngineUnresponsive
			failures[browserType] = ProbeFailure{Streak: h.streak, Since: h.since}
		}
		engines[browserType] = status
	}
	p.engines.Store(&engines)
	p.failures.Store(&failures)
}

// watchDisconnect registers the handler that removes browser from the pool
// when it disconnects. The caller holds p.mu.
func (p *browserPool) watchDisconnect(browserType BrowserType, browser playwright.Browser) {
	browser.OnDisconnected(func(playwright.Browser) {
		p.disconnected(browserType, browser)
	})
}

// disconnected handles browser's disconnect event. Playwright delivers events
// and call replies on one dispatch goroutine, and Stop holds the pool lock
// while it waits on browser.Close, so the handling runs in its own goroutine:
// waiting here for the lock would deadlock Stop.
func (p *browserPool) disconnected(browserType BrowserType, browser playwright.Browser) {
	p.background.Add(1)
	go func() {
		defer p.background.Done()
		p.engineLost(browserType, browser)
	}()
}

// engineLost removes browser's engine from the pool, if it still serves
// browserType, so the next NewContext launches a new one. It drops the
// engine's user agent, probe state and reprobes, and its contexts without
// closing them, and reports the contexts to the lost handler. A late event
// from a browser the pool has already replaced, or one arriving while or
// after Stop runs, changes nothing.
func (p *browserPool) engineLost(browserType BrowserType, browser playwright.Browser) {
	p.mu.Lock()
	if !p.runningWith(browserType, browser) {
		p.mu.Unlock()
		slog.Debug("ignoring disconnect of a browser the pool no longer holds", "browserType", browserType)
		return
	}
	delete(p.browsers, browserType)
	delete(p.userAgents, browserType)
	p.health[browser].stopReprobe()
	delete(p.health, browser)
	var lost []playwright.BrowserContext
	for browserContext, contextType := range p.contextTypes {
		if contextType == browserType {
			lost = append(lost, browserContext)
			delete(p.contextTypes, browserContext)
		}
	}
	if stats, ok := p.stats[browserType]; ok {
		stats.Running = false
		stats.ActiveContexts -= len(lost)
		stats.TotalClosed += len(lost)
	}
	p.publishEnginesLocked()
	handler := p.lostHandler
	// Record the lost contexts before telling the handler, so a session
	// creation that misses the handler finds its context here.
	p.lostMu.Lock()
	for _, browserContext := range lost {
		p.lost[browserContext] = struct{}{}
	}
	p.lostMu.Unlock()
	p.mu.Unlock()

	var dropped []playwright.BrowserContext
	if handler != nil && len(lost) > 0 {
		dropped = handler(browserType, lost)
	}
	p.lostMu.Lock()
	for _, browserContext := range dropped {
		delete(p.lost, browserContext)
	}
	p.lostMu.Unlock()
	slog.Warn("browser engine lost: its browser disconnected; the next session on it relaunches the engine",
		"browserType", browserType, "sessionsDropped", len(dropped))
}

// probeAfterAbandon starts a probe of browserType's engine after a context
// creation on it, abandoned by its caller, went unanswered for probeTimeout,
// unless a probe is running or the engine is already unresponsive: its
// reprobes cover it.
func (p *browserPool) probeAfterAbandon(browserType BrowserType) {
	p.mu.Lock()
	defer p.mu.Unlock()
	browser, ok := p.browsers[browserType]
	if !p.running || !ok {
		return
	}
	h := p.healthLocked(browser)
	if h.unresponsive() {
		return
	}
	p.startProbeLocked(browserType, browser, h)
}

// reprobe is run by h's timer reprobeInterval after a failed probe's result.
// It starts the next probe while browser still serves browserType with h as
// its state and is unresponsive. The caller does not hold p.mu.
func (p *browserPool) reprobe(browserType BrowserType, browser playwright.Browser, h *engineHealth) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.currentLocked(browserType, browser, h) || !h.unresponsive() {
		return
	}
	h.reprobe = nil
	p.startProbeLocked(browserType, browser, h)
}

// currentLocked reports whether the pool is running with browser serving
// browserType and h as its probe state. The caller holds p.mu.
func (p *browserPool) currentLocked(browserType BrowserType, browser playwright.Browser, h *engineHealth) bool {
	return p.runningWith(browserType, browser) && p.health[browser] == h
}

// startProbeLocked starts a probe of browser unless one is running. The
// caller holds p.mu.
func (p *browserPool) startProbeLocked(browserType BrowserType, browser playwright.Browser, h *engineHealth) {
	if h.probing {
		return
	}
	h.probing = true
	slog.Debug("probing browser engine", "browserType", browserType, "failedProbes", h.streak)
	p.background.Add(1)
	go func() {
		defer p.background.Done()
		p.probe(browserType, browser, h)
	}()
}

// probe checks whether browser answers and records the result: a failure
// extends the engine's failed-probe streak, marking it unresponsive and
// scheduling a reprobe, and an answer ends the streak. The result is dropped
// if the engine was lost or replaced, or the pool stopped, meanwhile.
func (p *browserPool) probe(browserType BrowserType, browser playwright.Browser, h *engineHealth) {
	err := p.probeContext(browserType, browser, h)

	p.mu.Lock()
	defer p.mu.Unlock()
	h.probing = false
	if !p.currentLocked(browserType, browser, h) {
		return
	}
	if err != nil {
		p.probeFailedLocked(browserType, browser, h, err)
		return
	}
	p.markRespondingLocked(browserType, h)
}

// probeContext creates and closes an empty context on browser, waiting up to
// p.probeTimeout for the context. A creation still running at the timeout
// finishes in the background and closes its context. While it runs, the next
// probe makes no browser call and fails at once, so at most one probe
// creation is outstanding per engine.
func (p *browserPool) probeContext(browserType BrowserType, browser playwright.Browser, h *engineHealth) error {
	// outstanding is not guarded by p.mu: the answer must not wait on the
	// pool lock, which prepareContext holds across a launch of another
	// engine, or that launch would fail this engine's probe.
	if !h.outstanding.CompareAndSwap(false, true) {
		return errors.New("the previous probe's context creation has not returned")
	}

	answered := make(chan error, 1)
	go func() {
		browserContext, err := browser.NewContext()
		h.outstanding.Store(false)
		answered <- err
		if err == nil {
			if closeErr := browserContext.Close(); closeErr != nil {
				slog.Debug("failed to close probe context", "browserType", browserType, "error", closeErr)
			}
		}
	}()

	timer := time.NewTimer(p.probeTimeout)
	defer timer.Stop()
	select {
	case err := <-answered:
		return err
	case <-timer.C:
		return fmt.Errorf("no context within %v", p.probeTimeout)
	}
}

// healthLocked returns browser's probe state, creating it if needed. The
// caller holds p.mu.
func (p *browserPool) healthLocked(browser playwright.Browser) *engineHealth {
	h := p.health[browser]
	if h == nil {
		h = &engineHealth{}
		p.health[browser] = h
	}
	return h
}

// probeFailedLocked extends browser's failed-probe streak, marking the engine
// unresponsive and logging that on the first failure, and schedules a
// reprobe reprobeInterval from now. The caller holds p.mu.
func (p *browserPool) probeFailedLocked(browserType BrowserType, browser playwright.Browser, h *engineHealth, cause error) {
	h.streak++
	if h.streak == 1 {
		h.since = p.now()
		slog.Error("browser engine is not responding: new sessions on it fail until it answers a probe",
			"browserType", browserType, "error", cause)
	}
	p.publishEnginesLocked()
	h.stopReprobe()
	h.reprobe = time.AfterFunc(p.reprobeInterval, func() {
		p.reprobe(browserType, browser, h)
	})
}

// markRespondingLocked ends browserType's failed-probe streak in h, clearing
// the unresponsive mark and its reprobes, and logs the change. The caller
// holds p.mu.
func (p *browserPool) markRespondingLocked(browserType BrowserType, h *engineHealth) {
	if !h.unresponsive() {
		return
	}
	h.streak = 0
	h.since = time.Time{}
	h.stopReprobe()
	p.publishEnginesLocked()
	slog.Info("browser engine is responding again", "browserType", browserType)
}
