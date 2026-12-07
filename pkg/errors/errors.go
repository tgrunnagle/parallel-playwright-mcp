// Package errors defines custom error codes and types for the Playwright MCP Server.
// These error types extend the standard JSON-RPC 2.0 error codes with application-specific
// codes for session, element, timeout, and navigation failures.
package errors

import (
	"fmt"
	"strings"
)

// Standard JSON-RPC 2.0 error codes (for reference).
const (
	CodeParseError     = -32700
	CodeInvalidRequest = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeInternalError  = -32603
)

// Custom Playwright MCP error codes.
const (
	CodeSessionNotFound   = -32001
	CodeElementNotFound   = -32002
	CodeTimeout           = -32003
	CodeNavigationFailed  = -32004
	CodeInteractionFailed = -32005
)

// MCPError is the interface all custom MCP errors implement.
// It extends the standard error interface with methods for JSON-RPC error responses.
type MCPError interface {
	error
	// ErrorCode returns the JSON-RPC error code for this error type.
	ErrorCode() int
	// ErrorData returns additional context for the error response data field.
	ErrorData() map[string]any
}

// SessionNotFoundError indicates the requested session ID does not exist.
type SessionNotFoundError struct {
	// SessionID is the browser session ID that was not found.
	SessionID string
	// Err is the optional underlying error for error wrapping.
	Err error
}

// Error implements the error interface.
func (e *SessionNotFoundError) Error() string {
	if e.SessionID == "" {
		if e.Err != nil {
			return fmt.Sprintf("session not found: %v", e.Err)
		}
		return "session not found"
	}
	if e.Err != nil {
		return fmt.Sprintf("session not found: %s: %v", e.SessionID, e.Err)
	}
	return fmt.Sprintf("session not found: %s", e.SessionID)
}

// ErrorCode returns the JSON-RPC error code for session not found errors.
func (e *SessionNotFoundError) ErrorCode() int {
	return CodeSessionNotFound
}

// ErrorData returns additional context for the error response.
func (e *SessionNotFoundError) ErrorData() map[string]any {
	data := map[string]any{
		"suggestion": SessionNotFoundSuggestion(),
	}
	if e.SessionID != "" {
		data["sessionId"] = e.SessionID
	}
	return data
}

// Unwrap returns the underlying error for error chain traversal.
func (e *SessionNotFoundError) Unwrap() error {
	return e.Err
}

// NewSessionNotFoundError creates a new SessionNotFoundError with the given session ID.
func NewSessionNotFoundError(sessionID string) *SessionNotFoundError {
	return &SessionNotFoundError{SessionID: sessionID}
}

// WrapSessionNotFoundError creates a SessionNotFoundError that wraps an underlying error.
func WrapSessionNotFoundError(sessionID string, err error) *SessionNotFoundError {
	return &SessionNotFoundError{SessionID: sessionID, Err: err}
}

// ElementNotFoundError indicates a selector or element ref did not resolve to exactly
// one element: it matched none, the ref is stale, or the selector matched several.
type ElementNotFoundError struct {
	// Selector is the CSS selector, XPath, or other selector that failed to match.
	Selector string
	// Timeout is the timeout in milliseconds that was used when waiting for the element.
	Timeout int
	// Message overrides the default "Element not found" message when set,
	// for example "Stale element ref" or "Selector matched 3 elements".
	Message string
	// Reason describes why the target did not resolve, when known.
	Reason string
	// Suggestion overrides the default suggestion when set.
	Suggestion string
	// Err is the optional underlying error for error wrapping.
	Err error
	// Matches describes the first elements a selector matched, for a
	// selector that matched several. Their text is page content, so it never
	// goes into Error's sentence: a tool result carries Matches as a second
	// content block, a JSON array.
	Matches []Match
}

// Match describes one element a selector matched: its tag name in lower case
// and its text.
type Match struct {
	Tag  string `json:"tag"`
	Text string `json:"text"`
}

// Error implements the error interface.
func (e *ElementNotFoundError) Error() string {
	if e.Message != "" {
		msg := strings.ToLower(e.Message[:1]) + e.Message[1:]
		if e.Selector != "" {
			msg += fmt.Sprintf(": selector %q", e.Selector)
		}
		if e.Reason != "" {
			msg += ": " + e.Reason
		}
		if e.Err != nil {
			msg += fmt.Sprintf(": %v", e.Err)
		}
		return msg
	}
	if e.Selector == "" {
		if e.Err != nil {
			return fmt.Sprintf("element not found: %v", e.Err)
		}
		return "element not found"
	}
	if e.Timeout > 0 {
		if e.Err != nil {
			return fmt.Sprintf("element not found: selector %q after %dms: %v", e.Selector, e.Timeout, e.Err)
		}
		return fmt.Sprintf("element not found: selector %q after %dms", e.Selector, e.Timeout)
	}
	if e.Err != nil {
		return fmt.Sprintf("element not found: selector %q: %v", e.Selector, e.Err)
	}
	return fmt.Sprintf("element not found: selector %q", e.Selector)
}

// ErrorCode returns the JSON-RPC error code for element not found errors.
func (e *ElementNotFoundError) ErrorCode() int {
	return CodeElementNotFound
}

// ErrorData returns additional context for the error response.
func (e *ElementNotFoundError) ErrorData() map[string]any {
	data := map[string]any{
		"suggestion": e.suggestion(),
	}
	if e.Selector != "" {
		data["selector"] = e.Selector
	}
	if e.Reason != "" {
		data["reason"] = e.Reason
	}
	if e.Timeout > 0 {
		data["timeout"] = e.Timeout
	}
	return data
}

// Unwrap returns the underlying error for error chain traversal.
func (e *ElementNotFoundError) Unwrap() error {
	return e.Err
}

// suggestion returns the override suggestion, or the default one.
func (e *ElementNotFoundError) suggestion() string {
	if e.Suggestion != "" {
		return e.Suggestion
	}
	return SuggestElementNotFound
}

// NewStaleRefError creates the ElementNotFoundError returned when an element ref
// from an earlier snapshot resolves to no element on the current page.
func NewStaleRefError(ref string) *ElementNotFoundError {
	return &ElementNotFoundError{
		Message:    MsgStaleRef,
		Reason:     fmt.Sprintf("ref %s is not on the current page", ref),
		Suggestion: StaleRefSuggestion(),
	}
}

// NewMultipleMatchError creates the ElementNotFoundError returned when a selector
// matches more than one element. matches describes the first matches; they go
// in Matches, and the error text, which ends at the count and the suggestion,
// says only that they follow as JSON in the next content block.
func NewMultipleMatchError(selector string, count int, matches []Match, err error) *ElementNotFoundError {
	e := &ElementNotFoundError{
		Selector:   selector,
		Message:    fmt.Sprintf("Selector matched %d elements", count),
		Suggestion: MultipleMatchSuggestion(),
		Err:        err,
		Matches:    matches,
	}
	if len(matches) > 0 {
		e.Reason = fmt.Sprintf("the first %d are described as JSON in the next content block", len(matches))
	}
	return e
}

// NewElementNotFoundError creates a new ElementNotFoundError with the given selector and timeout.
func NewElementNotFoundError(selector string, timeout int) *ElementNotFoundError {
	return &ElementNotFoundError{Selector: selector, Timeout: timeout}
}

// WrapElementNotFoundError creates an ElementNotFoundError that wraps an underlying error.
func WrapElementNotFoundError(selector string, timeout int, err error) *ElementNotFoundError {
	return &ElementNotFoundError{Selector: selector, Timeout: timeout, Err: err}
}

// TimeoutError indicates an operation exceeded its timeout.
type TimeoutError struct {
	// Operation describes the operation that timed out.
	Operation string
	// Timeout is the timeout value in milliseconds.
	Timeout int
	// Err is the optional underlying error for error wrapping.
	Err error
	// Hint replaces SuggestTimeout as the suggestion when set, for example
	// with LoadTimedOutReadableSuggestion when the page can be read anyway.
	Hint string
}

// suggestion returns the advice for e: its Hint, or SuggestTimeout.
func (e *TimeoutError) suggestion() string {
	if e.Hint != "" {
		return e.Hint
	}
	return SuggestTimeout
}

// Error implements the error interface.
func (e *TimeoutError) Error() string {
	if e.Operation == "" {
		if e.Timeout > 0 {
			if e.Err != nil {
				return fmt.Sprintf("operation timed out after %dms: %v", e.Timeout, e.Err)
			}
			return fmt.Sprintf("operation timed out after %dms", e.Timeout)
		}
		if e.Err != nil {
			return fmt.Sprintf("operation timed out: %v", e.Err)
		}
		return "operation timed out"
	}
	if e.Timeout > 0 {
		if e.Err != nil {
			return fmt.Sprintf("%s timed out after %dms: %v", e.Operation, e.Timeout, e.Err)
		}
		return fmt.Sprintf("%s timed out after %dms", e.Operation, e.Timeout)
	}
	if e.Err != nil {
		return fmt.Sprintf("%s timed out: %v", e.Operation, e.Err)
	}
	return fmt.Sprintf("%s timed out", e.Operation)
}

// ErrorCode returns the JSON-RPC error code for timeout errors.
func (e *TimeoutError) ErrorCode() int {
	return CodeTimeout
}

// ErrorData returns additional context for the error response.
func (e *TimeoutError) ErrorData() map[string]any {
	data := map[string]any{
		"suggestion": e.suggestion(),
	}
	if e.Operation != "" {
		data["operation"] = e.Operation
	}
	if e.Timeout > 0 {
		data["timeout"] = e.Timeout
	}
	return data
}

// Unwrap returns the underlying error for error chain traversal.
func (e *TimeoutError) Unwrap() error {
	return e.Err
}

// NewTimeoutError creates a new TimeoutError with the given operation and timeout.
func NewTimeoutError(operation string, timeout int) *TimeoutError {
	return &TimeoutError{Operation: operation, Timeout: timeout}
}

// WrapTimeoutError creates a TimeoutError that wraps an underlying error.
func WrapTimeoutError(operation string, timeout int, err error) *TimeoutError {
	return &TimeoutError{Operation: operation, Timeout: timeout, Err: err}
}

// NavigationError indicates a page load or navigation failure.
type NavigationError struct {
	// URL is the URL that failed to load.
	URL string
	// Reason describes why the navigation failed.
	Reason string
	// Hint replaces SuggestNavigationFailed as the suggestion when set, for
	// example with HTTPStatusHint for an HTTP error status.
	Hint string
	// Err is the optional underlying error for error wrapping.
	Err error
}

// Error implements the error interface.
func (e *NavigationError) Error() string {
	if e.URL == "" {
		if e.Reason != "" {
			if e.Err != nil {
				return fmt.Sprintf("navigation failed: %s: %v", e.Reason, e.Err)
			}
			return fmt.Sprintf("navigation failed: %s", e.Reason)
		}
		if e.Err != nil {
			return fmt.Sprintf("navigation failed: %v", e.Err)
		}
		return "navigation failed"
	}
	if e.Reason != "" {
		if e.Err != nil {
			return fmt.Sprintf("navigation to %q failed: %s: %v", e.URL, e.Reason, e.Err)
		}
		return fmt.Sprintf("navigation to %q failed: %s", e.URL, e.Reason)
	}
	if e.Err != nil {
		return fmt.Sprintf("navigation to %q failed: %v", e.URL, e.Err)
	}
	return fmt.Sprintf("navigation to %q failed", e.URL)
}

// ErrorCode returns the JSON-RPC error code for navigation errors.
func (e *NavigationError) ErrorCode() int {
	return CodeNavigationFailed
}

// ErrorData returns additional context for the error response.
func (e *NavigationError) ErrorData() map[string]any {
	data := map[string]any{
		"suggestion": e.suggestion(),
	}
	if e.URL != "" {
		data["url"] = e.URL
	}
	if e.Reason != "" {
		data["reason"] = e.Reason
	}
	return data
}

// Unwrap returns the underlying error for error chain traversal.
func (e *NavigationError) Unwrap() error {
	return e.Err
}

// suggestion returns the hint, or the default suggestion.
func (e *NavigationError) suggestion() string {
	if e.Hint != "" {
		return e.Hint
	}
	return SuggestNavigationFailed
}

// HTTPStatusHint returns the suggestion for a response with the given HTTP
// error status, for NavigationError.Hint: what the status says about the
// server, not about the URL's format. It returns "" for a status with no hint
// of its own, which keeps the default suggestion.
func HTTPStatusHint(status int) string {
	switch {
	case status == 401, status == 403:
		return SuggestHTTPRefused
	case status == 402:
		return SuggestHTTPPaymentRequired
	case status == 404, status == 410:
		return SuggestHTTPNotFound
	case status == 429:
		return SuggestHTTPRateLimited
	case status >= 500:
		return SuggestHTTPServerError
	default:
		return ""
	}
}

// NewNavigationError creates a new NavigationError with the given URL and reason.
func NewNavigationError(url, reason string) *NavigationError {
	return &NavigationError{URL: url, Reason: reason}
}

// WrapNavigationError creates a NavigationError that wraps an underlying error.
func WrapNavigationError(url, reason string, err error) *NavigationError {
	return &NavigationError{URL: url, Reason: reason, Err: err}
}

// InteractionError indicates an element interaction failed for a reason other
// than a missing element or a timeout.
type InteractionError struct {
	// Operation is the tool operation that failed (click, fill, ...).
	Operation string
	// Target is the selector or ref the operation acted on.
	Target string
	// Err is the optional underlying error for error wrapping.
	Err error
}

// Error implements the error interface.
func (e *InteractionError) Error() string {
	msg := "interaction failed"
	if e.Operation != "" {
		msg = e.Operation + " failed"
	}
	if e.Target != "" {
		msg += " on " + e.Target
	}
	if e.Err != nil {
		msg += fmt.Sprintf(": %v", e.Err)
	}
	return msg
}

// ErrorCode returns the JSON-RPC error code for interaction errors.
func (e *InteractionError) ErrorCode() int {
	return CodeInteractionFailed
}

// ErrorData returns additional context for the error response.
func (e *InteractionError) ErrorData() map[string]any {
	data := map[string]any{
		"suggestion": InteractionFailedSuggestion(),
	}
	if e.Operation != "" {
		data["operation"] = e.Operation
	}
	if e.Target != "" {
		data["selector"] = e.Target
	}
	return data
}

// Unwrap returns the underlying error for error chain traversal.
func (e *InteractionError) Unwrap() error {
	return e.Err
}

// WrapInteractionError creates an InteractionError that wraps an underlying error.
func WrapInteractionError(operation, target string, err error) *InteractionError {
	return &InteractionError{Operation: operation, Target: target, Err: err}
}

// InvalidParamsError indicates a tool argument failed validation.
type InvalidParamsError struct {
	// Param is the name of the invalid parameter.
	Param string
	// Reason describes why the value was rejected.
	Reason string
}

// Error implements the error interface.
func (e *InvalidParamsError) Error() string {
	if e.Reason == "" {
		return fmt.Sprintf("invalid parameter %q", e.Param)
	}
	return fmt.Sprintf("invalid parameter %q: %s", e.Param, e.Reason)
}

// ErrorCode returns the JSON-RPC error code for invalid parameter errors.
func (e *InvalidParamsError) ErrorCode() int {
	return CodeInvalidParams
}

// ErrorData returns additional context for the error response.
func (e *InvalidParamsError) ErrorData() map[string]any {
	data := map[string]any{
		"suggestion": SuggestInvalidParams,
	}
	if e.Param != "" {
		data["parameter"] = e.Param
	}
	if e.Reason != "" {
		data["reason"] = e.Reason
	}
	return data
}

// NewInvalidParamsError creates a new InvalidParamsError for the named parameter.
func NewInvalidParamsError(param, reason string) *InvalidParamsError {
	return &InvalidParamsError{Param: param, Reason: reason}
}

// Compile-time interface compliance checks.
var (
	_ MCPError = (*InvalidParamsError)(nil)
	_ MCPError = (*SessionNotFoundError)(nil)
	_ MCPError = (*ElementNotFoundError)(nil)
	_ MCPError = (*TimeoutError)(nil)
	_ MCPError = (*NavigationError)(nil)
	_ MCPError = (*InteractionError)(nil)
)
