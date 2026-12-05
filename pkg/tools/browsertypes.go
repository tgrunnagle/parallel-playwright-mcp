package tools

import (
	stderrors "errors"
	"fmt"
	"slices"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
)

// allBrowserTypes are the browser engines the server supports, in the order
// error texts list them.
var allBrowserTypes = []browser.BrowserType{browser.BrowserChromium, browser.BrowserFirefox, browser.BrowserWebKit}

// BrowserTypes are the browser engines the tools that start sessions
// (session_create, navigate_and_extract_text, and fetch reading a PDF) may
// use, and the one a call that names no browserType uses. A nil *BrowserTypes
// enables all three, with Chromium the default; the server builds it from
// browser.enabledTypes and browser.defaultType.
type BrowserTypes struct {
	// Enabled lists the engines a call may use. Empty enables all three.
	Enabled []browser.BrowserType
	// Default is the engine a call that names none uses. Empty means
	// Chromium.
	Default browser.BrowserType
}

// enabled returns the engines a call may use.
func (bt *BrowserTypes) enabled() []browser.BrowserType {
	if bt == nil || len(bt.Enabled) == 0 {
		return allBrowserTypes
	}
	return bt.Enabled
}

// defaultType returns the engine a call that names none uses.
func (bt *BrowserTypes) defaultType() browser.BrowserType {
	if bt == nil || bt.Default == "" {
		return browser.BrowserChromium
	}
	return bt.Default
}

// resolve returns the engine the browserType argument value names: the
// default when it is empty. A value that names no engine, or an engine the
// server has not enabled, returns the [-32602] result on browserType instead,
// before any session manager call.
func (bt *BrowserTypes) resolve(value string) (browser.BrowserType, *mcp.CallToolResult) {
	if value == "" {
		return bt.defaultType(), nil
	}
	requested := browser.BrowserType(value)
	if !slices.Contains(allBrowserTypes, requested) {
		return "", paramErrorResult("browserType", fmt.Sprintf("Invalid browserType: %s. Must be chromium, firefox, or webkit", value))
	}
	if !slices.Contains(bt.enabled(), requested) {
		return "", bt.disabledResult(requested)
	}
	return requested, nil
}

// disabledResult is the [-32602] result on browserType for an engine the
// server has not enabled, naming the enabled ones.
func (bt *BrowserTypes) disabledResult(requested browser.BrowserType) *mcp.CallToolResult {
	names := make([]string, 0, len(bt.enabled()))
	for _, t := range bt.enabled() {
		names = append(names, string(t))
	}
	return paramErrorResult("browserType", fmt.Sprintf("browserType %s is not enabled on this server; enabled: %s", requested, strings.Join(names, ", ")))
}

// disabledErrorResult returns disabledResult when err says the browser pool
// refused requested as disabled, and false for any other error.
func (bt *BrowserTypes) disabledErrorResult(err error, requested browser.BrowserType) (*mcp.CallToolResult, bool) {
	if !stderrors.Is(err, browser.ErrBrowserTypeDisabled) {
		return nil, false
	}
	return bt.disabledResult(requested), true
}
