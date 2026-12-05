package tools

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/mxschmitt/playwright-go"
)

// evalFunc is a mock's Evaluate: it answers a script's source and arguments.
type evalFunc func(expression string, arg ...any) (any, error)

// readLocator is the mock locator a mock page or locator returns for a read
// engine selector. Its TextContent answers the read the way the engine does,
// by calling eval with the script's source and its argument (none when the
// read passes nil), as the mock's Evaluate used to be called, and writing the
// result as the engine's JSON.
type readLocator struct {
	mockLocator
	eval   evalFunc
	script string
	args   any
	// timeout is the timeout TextContent was called with.
	timeout *float64
}

// parseReadSelector returns the script and arguments of a read engine
// selector, the arguments decoded with whole numbers as int, and false for
// any other selector.
func parseReadSelector(selector string) (script string, args any, ok bool) {
	body, found := strings.CutPrefix(selector, readEngineName+"=")
	if !found {
		return "", nil, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil {
		return "", nil, false
	}
	var req struct {
		Script string          `json:"script"`
		Args   json.RawMessage `json:"args"`
	}
	if json.Unmarshal(raw, &req) != nil {
		return "", nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(req.Args))
	dec.UseNumber()
	if err := dec.Decode(&args); err != nil {
		args = nil
	}
	return req.Script, wholeNumbers(args), true
}

// wholeNumbers returns v with every json.Number that is a whole number as an
// int and every other as a float64.
func wholeNumbers(v any) any {
	switch x := v.(type) {
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return int(n)
		}
		f, _ := x.Float64()
		return f
	case map[string]any:
		for k, e := range x {
			x[k] = wholeNumbers(e)
		}
	case []any:
		for i, e := range x {
			x[i] = wholeNumbers(e)
		}
	}
	return v
}

// readFor returns the mock locator answering selector through eval when it is
// a read engine selector, and nil otherwise.
func readFor(selector string, eval evalFunc) playwright.Locator {
	script, args, ok := parseReadSelector(selector)
	if !ok {
		return nil
	}
	return &readLocator{eval: eval, script: script, args: args}
}

func (r *readLocator) TextContent(options ...playwright.LocatorTextContentOptions) (string, error) {
	if len(options) > 0 {
		r.timeout = options[0].Timeout
	}
	src, ok := readScripts()[r.script]
	if !ok {
		return `{"error":"unknown read script"}`, nil
	}
	var arg []any
	if r.args != nil {
		arg = []any{r.args}
	}
	// The script runs as Playwright's wait does: a timeout returns
	// playwright.ErrTimeout when it passes, and the script runs on.
	type answer struct {
		v   any
		err error
	}
	ch := make(chan answer, 1)
	go func() {
		v, err := r.eval(src, arg...)
		ch <- answer{v, err}
	}()
	var expired <-chan time.Time
	if r.timeout != nil {
		expired = time.After(time.Duration(*r.timeout * float64(time.Millisecond)))
	}
	var v any
	select {
	case a := <-ch:
		if a.err != nil {
			return "", a.err
		}
		v = a.v
	case <-expired:
		return "", fmt.Errorf("%w: Timeout %vms exceeded.", playwright.ErrTimeout, *r.timeout)
	}
	raw, err := json.Marshal(map[string]any{"value": v})
	if err != nil {
		return "", err
	}
	return string(raw), nil
}
