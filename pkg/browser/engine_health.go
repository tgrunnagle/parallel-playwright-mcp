package browser

import (
	"fmt"
	"log/slog"
	"time"

	"github.com/mxschmitt/playwright-go"
)

// This file holds the pool's engine recovery: the disconnect handling that
// drops a lost engine and its contexts, and the probe that marks an engine
// unresponsive.

// engineHealth is one engine's probe state. The pool lock guards it.
type engineHealth struct {
	// unresponsive is set when a probe fails and cleared when a probe or a
	// context creation on the engine succeeds.
	unresponsive bool
	// probing is set while a probe runs.
	probing bool
	// lastProbe is when the latest probe started.
	lastProbe time.Time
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

// publishEnginesLocked publishes the engines' statuses for Engines. The
// caller holds p.mu and calls it after any change to p.browsers or an
// engine's mark.
func (p *browserPool) publishEnginesLocked() {
	engines := make(map[BrowserType]EngineStatus, len(p.browsers))
	for browserType := range p.browsers {
		status := EngineOK
		if h := p.health[browserType]; h != nil && h.unresponsive {
			status = EngineUnresponsive
		}
		engines[browserType] = status
	}
	p.engines.Store(&engines)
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
// engine's user agent, probe state, and contexts without closing them, and
// reports the contexts to the lost handler. A late event from a browser the
// pool has already replaced, or one arriving while or after Stop runs,
// changes nothing.
func (p *browserPool) engineLost(browserType BrowserType, browser playwright.Browser) {
	p.mu.Lock()
	if !p.runningWith(browserType, browser) {
		p.mu.Unlock()
		slog.Debug("ignoring disconnect of a browser the pool no longer holds", "browserType", browserType)
		return
	}
	delete(p.browsers, browserType)
	delete(p.userAgents, browserType)
	delete(p.health, browserType)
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
// creation on it was abandoned, unless one is running or the engine is
// already unresponsive and was probed within reprobeInterval.
func (p *browserPool) probeAfterAbandon(browserType BrowserType) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if h := p.health[browserType]; h != nil && h.unresponsive && p.now().Sub(h.lastProbe) < p.reprobeInterval {
		return
	}
	p.startProbeLocked(browserType)
}

// startProbeLocked starts a probe of browserType's engine unless one is
// running or no engine is launched. The caller holds p.mu.
func (p *browserPool) startProbeLocked(browserType BrowserType) {
	browser, ok := p.browsers[browserType]
	if !p.running || !ok {
		return
	}
	h := p.healthLocked(browserType)
	if h.probing {
		return
	}
	h.probing = true
	h.lastProbe = p.now()
	slog.Debug("probing browser engine", "browserType", browserType)
	p.background.Add(1)
	go func() {
		defer p.background.Done()
		p.probe(browserType, browser)
	}()
}

// probe creates and closes an empty context on browser, waiting up to
// p.probeTimeout for the context, and marks the engine unresponsive when it
// does not arrive, or responding when it does. The result is dropped if the
// engine was replaced or the pool stopped meanwhile. A creation still running
// at the timeout finishes in the background and closes its context.
func (p *browserPool) probe(browserType BrowserType, browser playwright.Browser) {
	answered := make(chan error, 1)
	go func() {
		browserContext, err := browser.NewContext()
		answered <- err
		if err == nil {
			if closeErr := browserContext.Close(); closeErr != nil {
				slog.Debug("failed to close probe context", "browserType", browserType, "error", closeErr)
			}
		}
	}()

	timer := time.NewTimer(p.probeTimeout)
	defer timer.Stop()
	var err error
	select {
	case err = <-answered:
	case <-timer.C:
		err = fmt.Errorf("no context within %v", p.probeTimeout)
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.runningWith(browserType, browser) {
		return
	}
	if h := p.health[browserType]; h != nil {
		h.probing = false
	}
	if err != nil {
		p.markUnresponsiveLocked(browserType, err)
		return
	}
	p.markRespondingLocked(browserType)
}

// healthLocked returns browserType's probe state, creating it if needed. The
// caller holds p.mu.
func (p *browserPool) healthLocked(browserType BrowserType) *engineHealth {
	h := p.health[browserType]
	if h == nil {
		h = &engineHealth{}
		p.health[browserType] = h
	}
	return h
}

// markUnresponsiveLocked marks browserType's engine unresponsive, logging the
// change. The caller holds p.mu.
func (p *browserPool) markUnresponsiveLocked(browserType BrowserType, cause error) {
	h := p.healthLocked(browserType)
	if h.unresponsive {
		return
	}
	h.unresponsive = true
	p.publishEnginesLocked()
	slog.Error("browser engine is not responding: new sessions on it fail until it answers a probe",
		"browserType", browserType, "error", cause)
}

// markRespondingLocked clears browserType's unresponsive mark, logging the
// change. The caller holds p.mu.
func (p *browserPool) markRespondingLocked(browserType BrowserType) {
	h := p.health[browserType]
	if h == nil || !h.unresponsive {
		return
	}
	h.unresponsive = false
	p.publishEnginesLocked()
	slog.Info("browser engine is responding again", "browserType", browserType)
}
