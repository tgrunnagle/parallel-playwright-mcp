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
// drops a lost engine and its contexts, the probe that marks an engine
// unresponsive and, while it is, reprobes it on a timer, and the rule that
// turns the engines' states into the status Engines reports per browser type.

// engineHealth is one launched browser's probe state, or an unanswered
// launch's. The pool lock guards it. It belongs to the browser, not its
// browser type or owner, and goes with it when the engine is lost or closed
// or the pool stops.
type engineHealth struct {
	// streak is the failed-probe streak: the consecutive failed probes since
	// the engine last answered. An engine with a streak is unresponsive. A
	// probe that answers, or a context creation that succeeds, ends it. For
	// an unanswered launch it counts the sweeps it has stayed unanswered.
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

// ProbeFailure is the failed-probe streak of a browser type Engines reports
// unresponsive.
type ProbeFailure struct {
	// Streak is the number of consecutive probes the engines have failed
	// since they last answered: the smallest streak among the engines the
	// status rests on. It is at least 1.
	Streak int
	// Since is when the streak's first probe failed: the latest such time
	// among those engines.
	Since time.Time
}

// ProbeFailures reports the failed-probe streak of each browser type Engines
// reports unresponsive, from the latest published snapshot.
func (p *browserPool) ProbeFailures() map[BrowserType]ProbeFailure {
	failures := make(map[BrowserType]ProbeFailure)
	if snapshot := p.failures.Load(); snapshot != nil {
		for browserType, failure := range *snapshot {
			failures[browserType] = failure
		}
	}
	return failures
}

// Engines reports the status of each browser type with a launched engine
// from the latest published snapshot.
func (p *browserPool) Engines() map[BrowserType]EngineStatus {
	engines := make(map[BrowserType]EngineStatus)
	if snapshot := p.engines.Load(); snapshot != nil {
		for browserType, status := range *snapshot {
			engines[browserType] = status
		}
	}
	return engines
}

// engineState is one engine, or one unanswered launch, as the status rule
// sees it.
type engineState struct {
	key    engineKey
	health *engineHealth
	// launched is false for a launch that has not returned.
	launched bool
}

// statesLocked returns every launched engine and every launch marked
// unresponsive. The caller holds p.mu.
func (p *browserPool) statesLocked() []engineState {
	states := make([]engineState, 0, len(p.browsers)+len(p.launches))
	for key, browser := range p.browsers {
		states = append(states, engineState{key: key, health: p.health[browser], launched: true})
	}
	for key, l := range p.launches {
		if l.health.unresponsive() {
			states = append(states, engineState{key: key, health: l.health})
		}
	}
	return states
}

// anyUnresponsiveLocked reports whether an engine, or a launch, is marked
// unresponsive. The caller holds p.mu.
func (p *browserPool) anyUnresponsiveLocked() bool {
	for _, s := range p.statesLocked() {
		if s.health.unresponsive() {
			return true
		}
	}
	return false
}

// publishEnginesLocked publishes the browser types' statuses for Engines and
// their failed-probe streaks for ProbeFailures. The caller holds p.mu and
// calls it after any change to p.browsers, p.launches, or a streak.
//
// One owner's engines never make a type unresponsive: a type is reported
// unresponsive only when every engine, launches that never returned
// included, is unresponsive and they serve at least two owners, with the
// smallest streak and the latest first failure among them; or when the zero
// owner's launched engine of that type is unresponsive, with its own streak.
// Every other type with a launched engine is ok.
func (p *browserPool) publishEnginesLocked() {
	states := p.statesLocked()
	engines := make(map[BrowserType]EngineStatus)
	failures := make(map[BrowserType]ProbeFailure)
	for _, s := range states {
		if s.launched {
			engines[s.key.browserType] = EngineOK
		}
	}

	owners := make(map[EngineOwner]struct{})
	every := len(states) > 0
	var shared ProbeFailure
	for _, s := range states {
		owners[s.key.owner] = struct{}{}
		if !s.health.unresponsive() {
			every = false
			break
		}
		if shared.Streak == 0 || s.health.streak < shared.Streak {
			shared.Streak = s.health.streak
		}
		if s.health.since.After(shared.Since) {
			shared.Since = s.health.since
		}
	}
	if every && len(owners) >= 2 {
		for _, s := range states {
			engines[s.key.browserType] = EngineUnresponsive
			failures[s.key.browserType] = shared
		}
	} else {
		for _, s := range states {
			if s.launched && s.key.owner.IsZero() && s.health.unresponsive() {
				engines[s.key.browserType] = EngineUnresponsive
				failures[s.key.browserType] = ProbeFailure{Streak: s.health.streak, Since: s.health.since}
			}
		}
	}
	p.engines.Store(&engines)
	p.failures.Store(&failures)
}

// watchDisconnect registers the handler that removes browser from the pool
// when it disconnects. The caller holds p.mu.
func (p *browserPool) watchDisconnect(key engineKey, browser playwright.Browser) {
	browser.OnDisconnected(func(playwright.Browser) {
		p.disconnected(key, browser)
	})
}

// disconnected handles browser's disconnect event. Playwright delivers events
// and call replies on one dispatch goroutine, and Stop holds the pool lock
// while it waits on browser.Close, so the handling runs in its own goroutine:
// waiting here for the lock would deadlock Stop.
func (p *browserPool) disconnected(key engineKey, browser playwright.Browser) {
	p.background.Add(1)
	go func() {
		defer p.background.Done()
		p.engineLost(key, browser)
	}()
}

// engineLost handles browser's disconnect. For an engine the pool closed, it
// gives back the engine's process slot. For one still serving key, it
// removes the engine from the pool, so the next NewContext for key launches a
// new one: it drops the engine's probe state and reprobes, its process slot,
// and its contexts without closing them, and reports the contexts to the lost
// handler. Other engines, and their contexts, stay as they are. A late event
// from a browser the pool has already replaced, or one arriving while or
// after Stop runs, changes nothing. For a closed engine that exited and for a
// lost one alike, it stops the engine's virtual display, if any, once the
// pool lock is released.
func (p *browserPool) engineLost(key engineKey, browser playwright.Browser) {
	p.mu.Lock()
	if !p.running {
		p.mu.Unlock()
		slog.Debug("ignoring disconnect of a browser while the pool is stopped", "browserType", key.browserType)
		return
	}
	if exited, display := p.exitedLocked(browser); exited {
		p.mu.Unlock()
		display.stop()
		slog.Debug("closed browser engine exited", key.logAttrs()...)
		return
	}
	if !p.runningWith(key, browser) {
		p.mu.Unlock()
		slog.Debug("ignoring disconnect of a browser the pool no longer holds", "browserType", key.browserType)
		return
	}
	p.removeEngineLocked(key, browser)
	display := p.releaseSlotLocked(browser)
	var lost []playwright.BrowserContext
	for browserContext, contextKey := range p.contextKeys {
		if contextKey == key {
			lost = append(lost, browserContext)
			delete(p.contextKeys, browserContext)
		}
	}
	if stats, ok := p.stats[key.browserType]; ok {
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
	display.stop()

	var dropped []playwright.BrowserContext
	if handler != nil && len(lost) > 0 {
		dropped = handler(key.browserType, lost)
	}
	p.lostMu.Lock()
	for _, browserContext := range dropped {
		delete(p.lost, browserContext)
	}
	p.lostMu.Unlock()
	slog.Warn("browser engine lost: its browser disconnected; the next session on it relaunches the engine",
		append(key.logAttrs(), "sessionsDropped", len(dropped))...)
}

// probeAfterAbandon starts a probe of key's engine after a context creation
// on it, abandoned by its caller, went unanswered for probeTimeout, unless a
// probe is running or the engine is already unresponsive: its reprobes cover
// it. When the engine's launch has not returned, it marks the launch
// unresponsive instead.
func (p *browserPool) probeAfterAbandon(key engineKey) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.running {
		return
	}
	browser, ok := p.browsers[key]
	if !ok {
		if l := p.launches[key]; l != nil && !l.health.unresponsive() {
			l.health.streak = 1
			l.health.since = p.now()
			slog.Error("browser engine launch is not responding: new sessions on it fail until it returns",
				key.logAttrs()...)
			p.publishEnginesLocked()
			p.scheduleSweepLocked()
		}
		return
	}
	h := p.healthLocked(browser)
	if h.unresponsive() {
		return
	}
	p.startProbeLocked(key, browser, h)
}

// reprobe is run by h's timer reprobeInterval after a failed probe's result.
// It starts the next probe while browser still serves key with h as its
// state and is unresponsive. The caller does not hold p.mu.
func (p *browserPool) reprobe(key engineKey, browser playwright.Browser, h *engineHealth) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.currentLocked(key, browser, h) || !h.unresponsive() {
		return
	}
	h.reprobe = nil
	p.startProbeLocked(key, browser, h)
}

// scheduleSweepLocked schedules a sweep reprobeInterval from now, unless one
// is pending or no engine is unresponsive. The caller holds p.mu.
func (p *browserPool) scheduleSweepLocked() {
	if p.sweep != nil || !p.anyUnresponsiveLocked() {
		return
	}
	p.sweep = time.AfterFunc(p.reprobeInterval, p.sweepEngines)
}

// sweepEngines runs while any engine is unresponsive: it probes every
// launched engine not marked unresponsive, whose own reprobes cover it, so a
// stall that reaches every engine is told from one owner's; extends the
// streak of each launch still unanswered; and schedules the next sweep.
func (p *browserPool) sweepEngines() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sweep = nil
	if !p.running || !p.anyUnresponsiveLocked() {
		return
	}
	for key, browser := range p.browsers {
		if h := p.healthLocked(browser); !h.unresponsive() {
			p.startProbeLocked(key, browser, h)
		}
	}
	for _, l := range p.launches {
		if l.health.unresponsive() {
			l.health.streak++
		}
	}
	p.publishEnginesLocked()
	p.scheduleSweepLocked()
}

// currentLocked reports whether the pool is running with browser serving
// key and h as its probe state. The caller holds p.mu.
func (p *browserPool) currentLocked(key engineKey, browser playwright.Browser, h *engineHealth) bool {
	return p.runningWith(key, browser) && p.health[browser] == h
}

// startProbeLocked starts a probe of browser unless one is running. The
// caller holds p.mu.
func (p *browserPool) startProbeLocked(key engineKey, browser playwright.Browser, h *engineHealth) {
	if h.probing {
		return
	}
	h.probing = true
	slog.Debug("probing browser engine", append(key.logAttrs(), "failedProbes", h.streak)...)
	p.background.Add(1)
	go func() {
		defer p.background.Done()
		p.probe(key, browser, h)
	}()
}

// probe checks whether browser answers and records the result: a failure
// extends the engine's failed-probe streak, marking it unresponsive and
// scheduling a reprobe, and an answer ends the streak. The result is dropped
// if the engine was lost, closed, or replaced, or the pool stopped,
// meanwhile.
func (p *browserPool) probe(key engineKey, browser playwright.Browser, h *engineHealth) {
	err := p.probeContext(key, browser, h)

	p.mu.Lock()
	defer p.mu.Unlock()
	h.probing = false
	if !p.currentLocked(key, browser, h) {
		return
	}
	if err != nil {
		p.probeFailedLocked(key, browser, h, err)
		return
	}
	p.markRespondingLocked(key, h)
}

// probeContext creates and closes an empty context on browser, waiting up to
// p.probeTimeout for the context. A creation still running at the timeout
// finishes in the background and closes its context. While it runs, the next
// probe makes no browser call and fails at once, so at most one probe
// creation is outstanding per engine.
func (p *browserPool) probeContext(key engineKey, browser playwright.Browser, h *engineHealth) error {
	// outstanding is not guarded by p.mu, so the answer never waits on the
	// pool lock: Stop holds it while it closes browsers.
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
				slog.Debug("failed to close probe context", "browserType", key.browserType, "error", closeErr)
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
// unresponsive and logging that on the first failure, schedules a reprobe
// reprobeInterval from now, and a sweep of the other engines. The caller
// holds p.mu.
func (p *browserPool) probeFailedLocked(key engineKey, browser playwright.Browser, h *engineHealth, cause error) {
	h.streak++
	if h.streak == 1 {
		h.since = p.now()
		slog.Error("browser engine is not responding: new sessions on it fail until it answers a probe",
			append(key.logAttrs(), "error", cause)...)
	}
	p.publishEnginesLocked()
	h.stopReprobe()
	h.reprobe = time.AfterFunc(p.reprobeInterval, func() {
		p.reprobe(key, browser, h)
	})
	p.scheduleSweepLocked()
}

// markRespondingLocked ends key's failed-probe streak in h, clearing the
// unresponsive mark and its reprobes, and logs the change. The caller holds
// p.mu.
func (p *browserPool) markRespondingLocked(key engineKey, h *engineHealth) {
	if !h.unresponsive() {
		return
	}
	h.streak = 0
	h.since = time.Time{}
	h.stopReprobe()
	p.publishEnginesLocked()
	slog.Info("browser engine is responding again", key.logAttrs()...)
}
