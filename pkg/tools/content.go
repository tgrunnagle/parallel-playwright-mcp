// Package tools contains MCP tool implementations for browser automation.
package tools

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/errors"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// DefaultMaxResponseChars is the default response budget: the maximum number of
// characters (Unicode code points) a content tool returns in one call.
const DefaultMaxResponseChars = 40000

// DefaultListLimit is the default number of items a list content tool returns.
const DefaultListLimit = 50

// evaluateTruncatedNotice is the pagination block evaluate returns when its result is cut.
const evaluateTruncatedNotice = "[truncated: result JSON is incomplete; narrow the expression]"

// ResponseConfig holds the response budget applied to content tools, and the
// navigation tools' wait for a bot challenge that clears on its own.
type ResponseConfig struct {
	// MaxResponseChars is the maximum number of characters (runes) a content tool
	// returns in its content block. Per-call maxChars values above it are clamped.
	MaxResponseChars int
	// ChallengeWait is how long navigate, go_back, go_forward, reload, and
	// navigate_and_extract_text wait, unless a call's challengeWaitMs says
	// otherwise, for a challenge that looks like it clears on its own; 0
	// turns the wait off.
	ChallengeWait time.Duration
	// HumanizeInput makes click and hover approach their element along a
	// pointer path and act at a random point in its central half, and fill
	// type its value key by key with random pauses. Off, they act as
	// Playwright's locator actions do.
	HumanizeInput bool
}

// DefaultResponseConfig returns a ResponseConfig with the default budget and
// challenge wait.
func DefaultResponseConfig() *ResponseConfig {
	return &ResponseConfig{MaxResponseChars: DefaultMaxResponseChars, ChallengeWait: DefaultChallengeWait}
}

// challengeWait returns the configured challenge wait, or DefaultChallengeWait
// when the config is nil.
func (c *ResponseConfig) challengeWait() time.Duration {
	if c == nil {
		return DefaultChallengeWait
	}
	return c.ChallengeWait
}

// humanize reports whether click, hover, and fill act like a person; false
// when the config is nil.
func (c *ResponseConfig) humanize() bool {
	return c != nil && c.HumanizeInput
}

// budget returns the configured response budget, falling back to the default
// when the config is nil or unset.
func (c *ResponseConfig) budget() int {
	if c == nil || c.MaxResponseChars <= 0 {
		return DefaultMaxResponseChars
	}
	return c.MaxResponseChars
}

// intParam reads an optional integer argument. It returns def when the argument is
// absent or null, and an InvalidParamsError when the value is not an integer or is
// below minValue.
func intParam(args map[string]any, name string, def, minValue int) (int, error) {
	raw, ok := args[name]
	if !ok || raw == nil {
		return def, nil
	}
	reason := "must be a non-negative integer"
	if minValue > 0 {
		reason = "must be a positive integer"
	}
	var v int
	switch n := raw.(type) {
	case float64:
		if n != math.Trunc(n) || n > math.MaxInt32 || n < math.MinInt32 {
			return 0, errors.NewInvalidParamsError(name, reason)
		}
		v = int(n)
	case int:
		v = n
	case int64:
		v = int(n)
	default:
		return 0, errors.NewInvalidParamsError(name, reason)
	}
	if v < minValue {
		return 0, errors.NewInvalidParamsError(name, reason)
	}
	return v, nil
}

// rangeIntParam is intParam with an upper bound and no default: it returns nil
// when the argument is absent or null, so the caller can leave the option
// unset, the value when it is a whole number from minValue to maxValue, and an
// InvalidParamsError naming name and the range for any other value, such as a
// fraction, a string, or a bool.
func rangeIntParam(args map[string]any, name string, minValue, maxValue int) (*int, error) {
	if raw, ok := args[name]; !ok || raw == nil {
		return nil, nil
	}
	v, err := intParam(args, name, minValue, minValue)
	if err != nil || v > maxValue {
		return nil, errors.NewInvalidParamsError(name, fmt.Sprintf("%s must be a whole number from %d to %d", name, minValue, maxValue))
	}
	return &v, nil
}

// textPageParams parses maxChars and offset for a text content tool. maxChars
// defaults to the budget and is clamped to it.
func textPageParams(args map[string]any, budget int) (maxChars, offset int, err error) {
	maxChars, err = maxCharsParam(args, budget)
	if err != nil {
		return 0, 0, err
	}
	offset, err = intParam(args, "offset", 0, 0)
	if err != nil {
		return 0, 0, err
	}
	return maxChars, offset, nil
}

// maxCharsParam parses maxChars, defaulting to the budget and clamping to it.
// A whole number above the budget is clamped whatever its size, even past the
// int range intParam accepts.
func maxCharsParam(args map[string]any, budget int) (int, error) {
	if n, ok := args["maxChars"].(float64); ok && n == math.Trunc(n) && n > float64(budget) {
		return budget, nil
	}
	maxChars, err := intParam(args, "maxChars", budget, 1)
	if err != nil {
		return 0, err
	}
	return min(maxChars, budget), nil
}

// listPageParams parses limit and offset for a list content tool.
func listPageParams(args map[string]any) (limit, offset int, err error) {
	limit, err = intParam(args, "limit", DefaultListLimit, 1)
	if err != nil {
		return 0, 0, err
	}
	offset, err = intParam(args, "offset", 0, 0)
	if err != nil {
		return 0, 0, err
	}
	return limit, offset, nil
}

// runePrefixEnd returns the byte index just past the first n runes of s.
func runePrefixEnd(s string, n int) int {
	i := 0
	for n > 0 && i < len(s) {
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
		n--
	}
	return i
}

// runeSlice returns the runes of s in [start, end).
func runeSlice(s string, start, end int) string {
	from := runePrefixEnd(s, start)
	to := from + runePrefixEnd(s[from:], end-start)
	return s[from:to]
}

// truncateContent slices content to at most maxChars runes starting at the rune
// offset. It returns the slice and the pagination notice; the notice is empty when
// the whole content fits from offset 0, meaning the result is a single block.
func truncateContent(content string, offset, maxChars int) (page, notice string) {
	total := utf8.RuneCountInString(content)
	if offset == 0 && total <= maxChars {
		return content, ""
	}
	if offset >= total {
		return "", fmt.Sprintf("[end of content: %d characters]", total)
	}
	end := offset + maxChars
	if end >= total {
		return runeSlice(content, offset, total), fmt.Sprintf("[end of content: %d characters]", total)
	}
	return runeSlice(content, offset, end),
		fmt.Sprintf("[truncated: %d more characters; call again with offset=%d]", total-end, end)
}

// pagedResult builds a tool result from a content block and an optional
// pagination block. The pagination block is a separate text content so page
// content can never write into it.
func pagedResult(content, notice string) *mcp.CallToolResult {
	if notice == "" {
		return mcp.NewToolResultText(content)
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{
			mcp.NewTextContent(content),
			mcp.NewTextContent(notice),
		},
	}
}

// textPageResult slices text by offset and maxChars and builds the paged result.
func textPageResult(text string, offset, maxChars int) *mcp.CallToolResult {
	page, notice := truncateContent(text, offset, maxChars)
	return pagedResult(page, notice)
}

// readTextPageResult is textPageResult for text a server script read from the
// page. When cut is set, the script cut the text at the transit cap, and the
// last page's notice, also when the text fits one call, says the server read
// only the start of a longer text in place of the end-of-content notice.
func readTextPageResult(text string, offset, maxChars int, cut bool) *mcp.CallToolResult {
	page, notice := truncateContent(text, offset, maxChars)
	if cut {
		if total := utf8.RuneCountInString(text); offset+maxChars >= total {
			notice = pageCutNotice(total)
		}
	}
	return pagedResult(page, notice)
}

// pageCutNotice is the last page's notice for text the page cut at the
// transit cap after its first total characters.
func pageCutNotice(total int) string {
	return fmt.Sprintf("[truncated: the server read the first %d characters of a longer text; narrow with a selector]", total)
}

// sourceBlock is the trailing content block of a text tool's result. It says
// where the content came from, so a caller can cite the page, see how fresh it
// is, and tell from contentHash whether the page changed between paging calls.
// Like the pagination block, it is a separate text content, so page content can
// never write into it.
type sourceBlock struct {
	// URL is the page's final URL, after any redirects.
	URL string `json:"url"`
	// Title is the page title; nil when it could not be read.
	Title *string `json:"title,omitempty"`
	// HTTPStatus is the response status of the document the page shows; nil
	// when it had no response (data: URLs, about:blank).
	HTTPStatus *int `json:"httpStatus,omitempty"`
	// ContentType is the response's media type, without parameters; set by
	// fetch only, and omitted when the response did not declare one.
	ContentType string `json:"contentType,omitempty"`
	// FetchedAt is when the content was extracted, in RFC 3339 UTC.
	FetchedAt string `json:"fetchedAt"`
	// TotalChars is the rune count of the full extraction, before slicing.
	TotalChars int `json:"totalChars"`
	// ContentHash is "sha256:" plus the first 16 hex characters of the SHA-256
	// of the full extraction.
	ContentHash string `json:"contentHash"`
	// Truncated is set by the browser text tools when the page's text was
	// longer than the transit cap and the server read only its start;
	// TotalChars and ContentHash then describe the text read.
	Truncated bool `json:"truncated,omitempty"`
	// SuspectedBlock is a short reason when the page looks like a bot challenge
	// or block page rather than the content asked for; empty otherwise.
	SuspectedBlock string `json:"suspectedBlock,omitempty"`
	// Challenge classifies the suspected block, set exactly when
	// SuspectedBlock is.
	Challenge *challenge `json:"challenge,omitempty"`
	// ChallengeWaitedMs is how long navigate_and_extract_text waited for a
	// challenge to clear, set only when a wait ran.
	ChallengeWaitedMs *int64 `json:"challengeWaitedMs,omitempty"`
	// ChallengeCleared is set when that wait ended with the challenge
	// cleared.
	ChallengeCleared bool `json:"challengeCleared,omitempty"`
	// MatchedElements is how many elements a caller-supplied selector matched,
	// set by the browser text tools only when it matched more than one, since
	// they read the first match only.
	MatchedElements int `json:"matchedElements,omitempty"`
	// PageCount is the number of pages in the document; set by fetch for a
	// PDF only.
	PageCount int `json:"pageCount,omitempty"`
	// LoadTimedOut is set by navigate_and_extract_text when the page's load
	// event had not fired by the end of the time for navigation, and the page
	// was read as it was then.
	LoadTimedOut bool `json:"loadTimedOut,omitempty"`
}

// contentHash returns "sha256:" plus the first 16 hex characters of the SHA-256
// of content.
func contentHash(content string) string {
	sum := sha256.Sum256([]byte(content))
	return "sha256:" + hex.EncodeToString(sum[:])[:16]
}

// shownStatus returns the HTTP status of the document page shows, from the
// session's record of it, or nil when the shown document had no response. The
// record follows a script redirect that resp, page.Goto's response, does not,
// including one to about:blank, which clears it. resp's status is used only
// for a page the session keeps no record for, as in unit tests.
func shownStatus(sess *session.BrowserSession, page playwright.Page, resp playwright.Response) *int {
	code, known, tracked := sess.ShownDocumentStatus(page)
	if tracked {
		if !known {
			return nil
		}
		return &code
	}
	if resp != nil {
		code := resp.Status()
		return &code
	}
	return nil
}

// newSourceBlock describes the source of content, the full extraction read from
// page. status is the shown document's response status, or nil when there is none;
// block is the suspected-block check. A title that cannot be read is omitted; it
// never fails the read.
func newSourceBlock(page playwright.Page, content string, status *int, block blockCheck) sourceBlock {
	ref := newPageRef(page, status, block)
	return sourceBlock{
		URL:            ref.URL,
		Title:          ref.Title,
		HTTPStatus:     ref.HTTPStatus,
		FetchedAt:      time.Now().UTC().Format(time.RFC3339),
		TotalChars:     utf8.RuneCountInString(content),
		ContentHash:    contentHash(content),
		SuspectedBlock: ref.SuspectedBlock,
		Challenge:      ref.Challenge,
	}
}

// withSourceBlock appends src as the last content block of result.
func withSourceBlock(result *mcp.CallToolResult, src sourceBlock) *mcp.CallToolResult {
	raw, _ := json.Marshal(src) // sourceBlock holds only strings and ints; marshaling cannot fail
	result.Content = append(result.Content, mcp.NewTextContent(string(raw)))
	return result
}

// listPageMeta is the pagination block of a list content tool.
type listPageMeta struct {
	Total    int  `json:"total"`
	Offset   int  `json:"offset"`
	Returned int  `json:"returned"`
	HasMore  bool `json:"hasMore"`
}

// pageRef says which page a list or element result was read from. It is the
// part of the source block that applies to a result with no single text to
// count or hash.
type pageRef struct {
	// URL is the page's URL, after any redirects.
	URL string `json:"url"`
	// Title is the page title; nil when it could not be read.
	Title *string `json:"title,omitempty"`
	// HTTPStatus is the response status of the document the page shows; nil
	// when it had no response.
	HTTPStatus *int `json:"httpStatus,omitempty"`
	// SuspectedBlock is a short reason when the page looks like a bot challenge
	// or block page; empty otherwise.
	SuspectedBlock string `json:"suspectedBlock,omitempty"`
	// Challenge classifies the suspected block, set exactly when
	// SuspectedBlock is.
	Challenge *challenge `json:"challenge,omitempty"`
}

// newPageRef describes page. status is the shown document's response status,
// or nil when there is none; block is the suspected-block check. A title that
// cannot be read is omitted; it never fails the read.
func newPageRef(page playwright.Page, status *int, block blockCheck) pageRef {
	ref := pageRef{URL: page.URL(), HTTPStatus: status, SuspectedBlock: block.reason, Challenge: block.challenge}
	if title, err := page.Title(); err == nil {
		ref.Title = &title
	} else {
		slog.Debug("could not read page title for page block", "error", err)
	}
	return ref
}

// pageListMeta is the second block of a list tool that reads a page (get_links,
// and query_selector with all): the pagination fields, then which page the
// items came from.
type pageListMeta struct {
	listPageMeta
	// Truncated is set by get_links when the page's links did not fit the
	// transit cap and the listing stopped early; the pagination fields count
	// the links read.
	Truncated bool `json:"truncated,omitempty"`
	pageRef
}

// withPageListMeta replaces the pagination block of a list tool's result, as
// paginateItems built it, with one that also says which page the items came
// from. It decodes the block rather than changing paginateItems, which the
// log tools share. truncated sets the block's truncated field.
func withPageListMeta(result *mcp.CallToolResult, ref pageRef, truncated bool) (*mcp.CallToolResult, error) {
	block, ok := mcp.AsTextContent(result.Content[1])
	if !ok {
		return nil, fmt.Errorf("pagination block is not text")
	}
	meta := pageListMeta{pageRef: ref, Truncated: truncated}
	if err := json.Unmarshal([]byte(block.Text), &meta.listPageMeta); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		return nil, err
	}
	result.Content[1] = mcp.NewTextContent(string(raw))
	return result, nil
}

// withPageRef appends ref as the last content block of result.
func withPageRef(result *mcp.CallToolResult, ref pageRef) *mcp.CallToolResult {
	raw, _ := json.Marshal(ref) // pageRef holds only strings and ints; marshaling cannot fail
	result.Content = append(result.Content, mcp.NewTextContent(string(raw)))
	return result
}

// paginateItems returns the page of items starting at offset, at most limit items,
// whose serialized JSON array fits in budget runes. items is in selection order:
// offset k skips the first k items. Trailing items that do not fit are dropped; a
// single item larger than the budget is returned alone, cut by cutItemToBudget, so
// the next offset always advances. When reverse is true the page is emitted in
// reverse selection order (used by the log tools, which select newest first but
// return entries oldest first).
//
// The first content block is the bare JSON array; the second is listPageMeta.
func paginateItems[T any](items []T, offset, limit, budget int, reverse bool) (*mcp.CallToolResult, error) {
	total := len(items)
	start := min(offset, total)
	end := start + min(limit, total-start)

	chosen := make([][]byte, 0, end-start)
	size := 2 // brackets
	for i := start; i < end; i++ {
		raw, err := json.Marshal(items[i])
		if err != nil {
			return nil, err
		}
		itemSize := utf8.RuneCount(raw)
		if len(chosen) > 0 {
			itemSize++ // comma
		}
		if size+itemSize > budget {
			if len(chosen) == 0 {
				cut, err := cutItemToBudget(raw, budget-2)
				if err != nil {
					return nil, err
				}
				chosen = append(chosen, cut)
			}
			break
		}
		size += itemSize
		chosen = append(chosen, raw)
	}

	if reverse {
		for i, j := 0, len(chosen)-1; i < j; i, j = i+1, j-1 {
			chosen[i], chosen[j] = chosen[j], chosen[i]
		}
	}

	meta, err := json.Marshal(listPageMeta{
		Total:    total,
		Offset:   offset,
		Returned: len(chosen),
		HasMore:  start+len(chosen) < total,
	})
	if err != nil {
		return nil, err
	}

	array := "[" + string(bytes.Join(chosen, []byte(","))) + "]"
	return &mcp.CallToolResult{
		Content: []mcp.Content{
			mcp.NewTextContent(array),
			mcp.NewTextContent(string(meta)),
		},
	}, nil
}

// truncatedItem stands in for an item that does not fit the budget even with every
// string value emptied, for example one with thousands of long object keys.
const truncatedItem = `{"truncated":true}`

// stringRef is one string value (not object key) inside a decoded JSON tree, with
// its serialized size in runes and a setter that replaces it in the tree.
type stringRef struct {
	value string
	cost  int
	set   func(string)
}

// collectStrings records a reference to every string value in v.
func collectStrings(v any, refs *[]stringRef) {
	visit := func(child any, set func(string)) {
		if s, ok := child.(string); ok {
			*refs = append(*refs, stringRef{value: s, cost: jsonStringCost(s), set: set})
			return
		}
		collectStrings(child, refs)
	}
	switch node := v.(type) {
	case map[string]any:
		for k, child := range node {
			visit(child, func(s string) { node[k] = s })
		}
	case []any:
		for i, child := range node {
			visit(child, func(s string) { node[i] = s })
		}
	}
}

// jsonStringCost is the size in runes of s serialized as a JSON string, including
// its quotes and escapes (json.Marshal writes <, > and & as six-rune escapes).
func jsonStringCost(s string) int {
	out, _ := json.Marshal(s) // marshaling a string cannot fail
	return utf8.RuneCount(out)
}

// cutString returns the longest rune prefix of s, ending with "…", whose serialized
// cost is at most target, along with that cost. When even "…" alone is over target,
// it returns the empty string.
func cutString(s string, target int) (string, int) {
	lo, hi := -1, utf8.RuneCountInString(s) // largest fitting prefix length is in [lo, hi)
	for hi-lo > 1 {
		mid := (lo + hi) / 2
		if jsonStringCost(s[:runePrefixEnd(s, mid)]+"…") <= target {
			lo = mid
		} else {
			hi = mid
		}
	}
	if lo < 0 {
		return "", jsonStringCost("")
	}
	cut := s[:runePrefixEnd(s, lo)] + "…"
	return cut, jsonStringCost(cut)
}

// cutItemToBudget shrinks one serialized item to fit in maxRunes. String values are
// cut longest first, each to the longest prefix whose serialized size fits, ending
// with "…". Each string is sized once and cut at most once by a binary search over
// candidate prefixes; the whole item is marshaled once at the end. If the item still
// does not fit once every string is empty, it is replaced by truncatedItem, or by
// null when even that does not fit. Below 4 runes nothing valid fits, and null is
// returned over budget.
func cutItemToBudget(raw []byte, maxRunes int) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var tree any
	if err := dec.Decode(&tree); err != nil {
		return nil, err
	}

	// Wrap the item so a bare string item is reachable through a reference too.
	holder := []any{tree}
	var refs []stringRef
	collectStrings(holder, &refs)
	slices.SortStableFunc(refs, func(a, b stringRef) int { return b.cost - a.cost })

	size := utf8.RuneCount(raw)
	for _, ref := range refs {
		excess := size - maxRunes
		if excess <= 0 {
			break
		}
		cut, cost := cutString(ref.value, ref.cost-excess)
		ref.set(cut)
		size -= ref.cost - cost
	}

	out, err := json.Marshal(holder[0])
	if err != nil {
		return nil, err
	}
	if utf8.RuneCount(out) <= maxRunes {
		return out, nil
	}
	if len(truncatedItem) <= maxRunes {
		return []byte(truncatedItem), nil
	}
	return []byte("null"), nil
}
