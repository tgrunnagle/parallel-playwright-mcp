package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mxschmitt/playwright-go"
	mcperrors "github.com/tgrunnagle/parallel-playwright-mcp/pkg/errors"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// mockLocator is a mock implementation of playwright.Locator for testing.
// Note: playwright.Locator has a Locator() method which conflicts with embedding,
// so we don't embed it and instead implement only the methods we need for testing.
type mockLocator struct {
	clickFunc             func(opts playwright.LocatorClickOptions) error
	fillFunc              func(value string, opts playwright.LocatorFillOptions) error
	pressSequentiallyFunc func(text string, opts playwright.LocatorPressSequentiallyOptions) error
	hoverFunc             func(opts playwright.LocatorHoverOptions) error
	pressFunc             func(key string, opts playwright.LocatorPressOptions) error
	selectOptionFunc      func(values playwright.SelectOptionValues, opts playwright.LocatorSelectOptionOptions) ([]string, error)
	countFunc             func() (int, error)
	evaluateFunc          func(expression string, arg any) (any, error)
	evaluateAllFunc       func(expression string, arg ...any) (any, error)
	ariaSnapshotFunc      func(opts playwright.LocatorAriaSnapshotOptions) (string, error)
	elementHandleFunc     func() (playwright.ElementHandle, error)
	elementHandlesFunc    func() ([]playwright.ElementHandle, error)
	waitForFunc           func(opts playwright.LocatorWaitForOptions) error
	filterFunc            func(opts playwright.LocatorFilterOptions)
	scrollIntoViewFunc    func(opts playwright.LocatorScrollIntoViewIfNeededOptions) error
	firstFunc             func() playwright.Locator
	isVisibleFunc         func() (bool, error)
}

func (m *mockLocator) Click(opts ...playwright.LocatorClickOptions) error {
	if m.clickFunc != nil {
		opt := playwright.LocatorClickOptions{}
		if len(opts) > 0 {
			opt = opts[0]
		}
		return m.clickFunc(opt)
	}
	return nil
}

func (m *mockLocator) Fill(value string, opts ...playwright.LocatorFillOptions) error {
	if m.fillFunc != nil {
		opt := playwright.LocatorFillOptions{}
		if len(opts) > 0 {
			opt = opts[0]
		}
		return m.fillFunc(value, opt)
	}
	return nil
}

func (m *mockLocator) PressSequentially(text string, opts ...playwright.LocatorPressSequentiallyOptions) error {
	if m.pressSequentiallyFunc != nil {
		opt := playwright.LocatorPressSequentiallyOptions{}
		if len(opts) > 0 {
			opt = opts[0]
		}
		return m.pressSequentiallyFunc(text, opt)
	}
	return nil
}

func (m *mockLocator) Hover(opts ...playwright.LocatorHoverOptions) error {
	if m.hoverFunc != nil {
		opt := playwright.LocatorHoverOptions{}
		if len(opts) > 0 {
			opt = opts[0]
		}
		return m.hoverFunc(opt)
	}
	return nil
}

func (m *mockLocator) Press(key string, opts ...playwright.LocatorPressOptions) error {
	if m.pressFunc != nil {
		opt := playwright.LocatorPressOptions{}
		if len(opts) > 0 {
			opt = opts[0]
		}
		return m.pressFunc(key, opt)
	}
	return nil
}

func (m *mockLocator) SelectOption(values playwright.SelectOptionValues, opts ...playwright.LocatorSelectOptionOptions) ([]string, error) {
	if m.selectOptionFunc != nil {
		opt := playwright.LocatorSelectOptionOptions{}
		if len(opts) > 0 {
			opt = opts[0]
		}
		return m.selectOptionFunc(values, opt)
	}
	return []string{}, nil
}

// Stub implementations for playwright.Locator interface methods not used in tests
func (m *mockLocator) All() ([]playwright.Locator, error)                { return nil, nil }
func (m *mockLocator) AllInnerTexts() ([]string, error)                  { return nil, nil }
func (m *mockLocator) AllTextContents() ([]string, error)                { return nil, nil }
func (m *mockLocator) And(locator playwright.Locator) playwright.Locator { return m }
func (m *mockLocator) AriaSnapshot(options ...playwright.LocatorAriaSnapshotOptions) (string, error) {
	if m.ariaSnapshotFunc != nil {
		opt := playwright.LocatorAriaSnapshotOptions{}
		if len(options) > 0 {
			opt = options[0]
		}
		return m.ariaSnapshotFunc(opt)
	}
	return "", nil
}
func (m *mockLocator) Blur(options ...playwright.LocatorBlurOptions) error { return nil }
func (m *mockLocator) BoundingBox(options ...playwright.LocatorBoundingBoxOptions) (*playwright.Rect, error) {
	return nil, nil
}
func (m *mockLocator) Check(options ...playwright.LocatorCheckOptions) error { return nil }
func (m *mockLocator) Clear(options ...playwright.LocatorClearOptions) error { return nil }
func (m *mockLocator) Count() (int, error) {
	if m.countFunc != nil {
		return m.countFunc()
	}
	return 0, nil
}
func (m *mockLocator) Dblclick(options ...playwright.LocatorDblclickOptions) error { return nil }
func (m *mockLocator) Describe(description string) playwright.Locator              { return m }
func (m *mockLocator) Description() (string, error)                                { return "", nil }
func (m *mockLocator) Drop(payload playwright.Payload, options ...playwright.LocatorDropOptions) error {
	return nil
}
func (m *mockLocator) DispatchEvent(typ string, eventInit interface{}, options ...playwright.LocatorDispatchEventOptions) error {
	return nil
}
func (m *mockLocator) DragTo(target playwright.Locator, options ...playwright.LocatorDragToOptions) error {
	return nil
}
func (m *mockLocator) ElementHandle(options ...playwright.LocatorElementHandleOptions) (playwright.ElementHandle, error) {
	if m.elementHandleFunc != nil {
		return m.elementHandleFunc()
	}
	return nil, nil
}
func (m *mockLocator) ElementHandles() ([]playwright.ElementHandle, error) {
	if m.elementHandlesFunc != nil {
		return m.elementHandlesFunc()
	}
	return nil, nil
}
func (m *mockLocator) ContentFrame() playwright.FrameLocator { return nil }
func (m *mockLocator) Evaluate(expression string, arg interface{}, options ...playwright.LocatorEvaluateOptions) (interface{}, error) {
	if m.evaluateFunc != nil {
		return m.evaluateFunc(expression, arg)
	}
	return nil, nil
}
func (m *mockLocator) EvaluateAll(expression string, arg ...interface{}) (interface{}, error) {
	if m.evaluateAllFunc != nil {
		return m.evaluateAllFunc(expression, arg...)
	}
	return nil, nil
}
func (m *mockLocator) EvaluateHandle(expression string, arg interface{}, options ...playwright.LocatorEvaluateHandleOptions) (playwright.JSHandle, error) {
	return nil, nil
}
func (m *mockLocator) Filter(options ...playwright.LocatorFilterOptions) playwright.Locator {
	if m.filterFunc != nil && len(options) > 0 {
		m.filterFunc(options[0])
	}
	return m
}
func (m *mockLocator) First() playwright.Locator {
	if m.firstFunc != nil {
		return m.firstFunc()
	}
	return m
}
func (m *mockLocator) Focus(options ...playwright.LocatorFocusOptions) error { return nil }
func (m *mockLocator) FrameLocator(selector string) playwright.FrameLocator  { return nil }
func (m *mockLocator) GetAttribute(name string, options ...playwright.LocatorGetAttributeOptions) (string, error) {
	return "", nil
}
func (m *mockLocator) GetByAltText(text interface{}, options ...playwright.LocatorGetByAltTextOptions) playwright.Locator {
	return m
}
func (m *mockLocator) GetByLabel(text interface{}, options ...playwright.LocatorGetByLabelOptions) playwright.Locator {
	return m
}
func (m *mockLocator) GetByPlaceholder(text interface{}, options ...playwright.LocatorGetByPlaceholderOptions) playwright.Locator {
	return m
}
func (m *mockLocator) GetByRole(role playwright.AriaRole, options ...playwright.LocatorGetByRoleOptions) playwright.Locator {
	return m
}
func (m *mockLocator) GetByTestId(testId interface{}) playwright.Locator { return m }
func (m *mockLocator) GetByText(text interface{}, options ...playwright.LocatorGetByTextOptions) playwright.Locator {
	return m
}
func (m *mockLocator) GetByTitle(text interface{}, options ...playwright.LocatorGetByTitleOptions) playwright.Locator {
	return m
}
func (m *mockLocator) HideHighlight() error { return nil }
func (m *mockLocator) Highlight() error     { return nil }
func (m *mockLocator) InnerHTML(options ...playwright.LocatorInnerHTMLOptions) (string, error) {
	return "", nil
}
func (m *mockLocator) InnerText(options ...playwright.LocatorInnerTextOptions) (string, error) {
	return "", nil
}
func (m *mockLocator) InputValue(options ...playwright.LocatorInputValueOptions) (string, error) {
	return "", nil
}
func (m *mockLocator) IsChecked(options ...playwright.LocatorIsCheckedOptions) (bool, error) {
	return false, nil
}
func (m *mockLocator) IsDisabled(options ...playwright.LocatorIsDisabledOptions) (bool, error) {
	return false, nil
}
func (m *mockLocator) IsEditable(options ...playwright.LocatorIsEditableOptions) (bool, error) {
	return false, nil
}
func (m *mockLocator) IsEnabled(options ...playwright.LocatorIsEnabledOptions) (bool, error) {
	return false, nil
}
func (m *mockLocator) IsHidden(options ...playwright.LocatorIsHiddenOptions) (bool, error) {
	return false, nil
}
func (m *mockLocator) IsVisible(options ...playwright.LocatorIsVisibleOptions) (bool, error) {
	if m.isVisibleFunc != nil {
		return m.isVisibleFunc()
	}
	return false, nil
}
func (m *mockLocator) Last() playwright.Locator { return m }
func (m *mockLocator) Locator(selectorOrLocator interface{}, options ...playwright.LocatorLocatorOptions) playwright.Locator {
	return m
}
func (m *mockLocator) Normalize() playwright.Locator                    { return m }
func (m *mockLocator) Nth(index int) playwright.Locator                 { return m }
func (m *mockLocator) Or(locator playwright.Locator) playwright.Locator { return m }
func (m *mockLocator) Page() (playwright.Page, error)                   { return nil, nil }
func (m *mockLocator) Screenshot(options ...playwright.LocatorScreenshotOptions) ([]byte, error) {
	return nil, nil
}
func (m *mockLocator) ScrollIntoViewIfNeeded(options ...playwright.LocatorScrollIntoViewIfNeededOptions) error {
	if m.scrollIntoViewFunc != nil {
		opt := playwright.LocatorScrollIntoViewIfNeededOptions{}
		if len(options) > 0 {
			opt = options[0]
		}
		return m.scrollIntoViewFunc(opt)
	}
	return nil
}
func (m *mockLocator) SelectText(options ...playwright.LocatorSelectTextOptions) error { return nil }
func (m *mockLocator) SetChecked(checked bool, options ...playwright.LocatorSetCheckedOptions) error {
	return nil
}
func (m *mockLocator) SetInputFiles(files interface{}, options ...playwright.LocatorSetInputFilesOptions) error {
	return nil
}
func (m *mockLocator) Tap(options ...playwright.LocatorTapOptions) error { return nil }
func (m *mockLocator) TextContent(options ...playwright.LocatorTextContentOptions) (string, error) {
	return "", nil
}
func (m *mockLocator) Type(text string, options ...playwright.LocatorTypeOptions) error { return nil }
func (m *mockLocator) Uncheck(options ...playwright.LocatorUncheckOptions) error        { return nil }
func (m *mockLocator) Visible() playwright.Locator                                      { return m }
func (m *mockLocator) Within(locator playwright.Locator) playwright.Locator             { return m }
func (m *mockLocator) WaitFor(options ...playwright.LocatorWaitForOptions) error {
	if m.waitForFunc != nil {
		opt := playwright.LocatorWaitForOptions{}
		if len(options) > 0 {
			opt = options[0]
		}
		return m.waitForFunc(opt)
	}
	return nil
}
func (m *mockLocator) WaitForFunction(expression string, arg any, options ...playwright.LocatorWaitForFunctionOptions) error {
	return nil
}
func (m *mockLocator) Err() error { return nil }

// mockInteractionPage is a mock implementation of playwright.Page for interaction testing.
type mockInteractionPage struct {
	playwright.Page
	locatorFunc  func(selector string, opts ...playwright.PageLocatorOptions) playwright.Locator
	keyboardFunc func() playwright.Keyboard
	urlFunc      func() string
	titleFunc    func() (string, error)
	snapshotFunc func(opts playwright.PageAriaSnapshotOptions) (string, error)
	waitFunc     func(opts playwright.PageWaitForLoadStateOptions) error
	getByText    func(text any, opts ...playwright.PageGetByTextOptions) playwright.Locator
	evaluateFunc func(expression string, arg ...any) (any, error)
}

func (m *mockInteractionPage) Evaluate(expression string, arg ...any) (any, error) {
	if m.evaluateFunc != nil {
		return m.evaluateFunc(expression, arg...)
	}
	panic("mockInteractionPage.Evaluate called without evaluateFunc set")
}

func (m *mockInteractionPage) GetByText(text any, opts ...playwright.PageGetByTextOptions) playwright.Locator {
	if m.getByText != nil {
		return m.getByText(text, opts...)
	}
	panic("mockInteractionPage.GetByText called without getByText set")
}

func (m *mockInteractionPage) AriaSnapshot(opts ...playwright.PageAriaSnapshotOptions) (string, error) {
	if m.snapshotFunc != nil {
		opt := playwright.PageAriaSnapshotOptions{}
		if len(opts) > 0 {
			opt = opts[0]
		}
		return m.snapshotFunc(opt)
	}
	return `- button "Go" [ref=e2]`, nil
}

// Frames returns no frames, so no password values are read for a snapshot.
func (m *mockInteractionPage) Frames() []playwright.Frame { return nil }

func (m *mockInteractionPage) URL() string {
	if m.urlFunc != nil {
		return m.urlFunc()
	}
	return "https://example.com/"
}

func (m *mockInteractionPage) Title() (string, error) {
	if m.titleFunc != nil {
		return m.titleFunc()
	}
	return "Example", nil
}

func (m *mockInteractionPage) WaitForLoadState(opts ...playwright.PageWaitForLoadStateOptions) error {
	if m.waitFunc != nil {
		opt := playwright.PageWaitForLoadStateOptions{}
		if len(opts) > 0 {
			opt = opts[0]
		}
		return m.waitFunc(opt)
	}
	return nil
}

func (m *mockInteractionPage) Locator(selector string, opts ...playwright.PageLocatorOptions) playwright.Locator {
	if m.locatorFunc != nil {
		return m.locatorFunc(selector, opts...)
	}
	panic("mockInteractionPage.Locator called without locatorFunc set")
}

func (m *mockInteractionPage) Keyboard() playwright.Keyboard {
	if m.keyboardFunc != nil {
		return m.keyboardFunc()
	}
	panic("mockInteractionPage.Keyboard called without keyboardFunc set")
}

// mockKeyboard is a mock implementation of playwright.Keyboard for testing.
type mockKeyboard struct {
	playwright.Keyboard
	pressFunc func(key string, opts ...playwright.KeyboardPressOptions) error
}

func (m *mockKeyboard) Press(key string, opts ...playwright.KeyboardPressOptions) error {
	if m.pressFunc != nil {
		return m.pressFunc(key, opts...)
	}
	return nil
}

// createInteractionSessionWithMockPage creates a BrowserSession with a mock page for interaction testing.
func createInteractionSessionWithMockPage(page *mockInteractionPage) *session.BrowserSession {
	sess := &session.BrowserSession{
		ID:          "sess-123",
		ActiveTabID: "tab-1",
		Pages:       make(map[string]playwright.Page),
	}
	if page != nil {
		sess.Pages["tab-1"] = page
	}
	return sess
}

// TestInteractionToolDescriptions checks that each targeted interaction tool's
// description names every error code it can return and the state summary's
// fields, in two to four sentences with the summary fields in the first.
func TestInteractionToolDescriptions(t *testing.T) {
	for _, tool := range []mcp.Tool{ClickTool(), TypeTool(), FillTool(), SelectOptionTool(), HoverTool(), PressKeyTool()} {
		t.Run(tool.Name, func(t *testing.T) {
			desc := tool.Description
			for _, want := range []string{"[-32001]", "[-32602]", "[-32002]", "[-32003]", "[-32005]", "newConsoleErrors", "failedRequests"} {
				if !strings.Contains(desc, want) {
					t.Errorf("description does not contain %q: %q", want, desc)
				}
			}
			if n := countSentences(desc); n < 2 || n > 4 {
				t.Errorf("description is %d sentences, want two to four: %q", n, desc)
			}
			if first, _, _ := strings.Cut(desc, ". "); !strings.Contains(first, stateSummaryDescription) {
				t.Errorf("first sentence %q does not list the state summary fields", first)
			}
			if !strings.HasSuffix(desc, openedTabDescription()) {
				t.Errorf("description does not end with openedTabDescription: %q", desc)
			}
		})
	}
}

// TestClickTool tests the click tool definition.
func TestClickTool(t *testing.T) {
	tool := ClickTool()

	if tool.Name != "click" {
		t.Errorf("Expected tool name 'click', got '%s'", tool.Name)
	}

	if tool.Description == "" {
		t.Error("Tool description should not be empty")
	}

	schema := tool.InputSchema
	if schema.Type != "object" {
		t.Errorf("Expected input schema type 'object', got '%s'", schema.Type)
	}

	props := schema.Properties
	if props == nil {
		t.Fatal("Input schema properties should not be nil")
	}

	// Check required parameters
	if _, ok := props["sessionId"]; !ok {
		t.Error("Expected 'sessionId' property in input schema")
	}
	if _, ok := props["selector"]; !ok {
		t.Error("Expected 'selector' property in input schema")
	}
	// Check optional parameters
	if _, ok := props["button"]; !ok {
		t.Error("Expected 'button' property in input schema")
	}
	if _, ok := props["clickCount"]; !ok {
		t.Error("Expected 'clickCount' property in input schema")
	}
	if _, ok := props["timeout"]; !ok {
		t.Error("Expected 'timeout' property in input schema")
	}

	// Verify required fields
	required := schema.Required
	foundSessionId := false
	foundSelector := false
	for _, r := range required {
		if r == "sessionId" {
			foundSessionId = true
		}
		if r == "selector" {
			foundSelector = true
		}
	}
	if !foundSessionId {
		t.Error("Expected 'sessionId' to be in required properties")
	}
	// selector and ref are mutually exclusive, so neither is required by the schema
	if foundSelector {
		t.Error("Expected 'selector' to be optional now that 'ref' can replace it")
	}
	if _, ok := props["ref"]; !ok {
		t.Error("Expected 'ref' property in input schema")
	}
	assertParamDescription(t, props, "button", "(default: left)")
	assertParamDescription(t, props, "clickCount", "from 1 to 3", "(default: 1)")
	assertParamRange(t, props, "clickCount", 1, 3)
}

// assertParamDescription checks that the named parameter's description
// contains each of want.
func assertParamDescription(t *testing.T, props map[string]any, name string, want ...string) {
	t.Helper()
	prop, _ := props[name].(map[string]any)
	desc, _ := prop["description"].(string)
	for _, w := range want {
		if !strings.Contains(desc, w) {
			t.Errorf("%s description %q does not contain %q", name, desc, w)
		}
	}
}

// assertParamRange checks that the named parameter's schema declares minimum
// and maximum.
func assertParamRange(t *testing.T, props map[string]any, name string, minimum, maximum float64) {
	t.Helper()
	prop, _ := props[name].(map[string]any)
	if fmt.Sprint(prop["minimum"]) != fmt.Sprint(minimum) || fmt.Sprint(prop["maximum"]) != fmt.Sprint(maximum) {
		t.Errorf("%s range = [%v, %v], want [%v, %v]", name, prop["minimum"], prop["maximum"], minimum, maximum)
	}
}

// TestTypeTool tests the type tool definition.
func TestTypeTool(t *testing.T) {
	tool := TypeTool()

	if tool.Name != "type" {
		t.Errorf("Expected tool name 'type', got '%s'", tool.Name)
	}

	if tool.Description == "" {
		t.Error("Tool description should not be empty")
	}

	schema := tool.InputSchema
	props := schema.Properties
	if props == nil {
		t.Fatal("Input schema properties should not be nil")
	}

	// Check required parameters
	if _, ok := props["sessionId"]; !ok {
		t.Error("Expected 'sessionId' property in input schema")
	}
	if _, ok := props["selector"]; !ok {
		t.Error("Expected 'selector' property in input schema")
	}
	if _, ok := props["text"]; !ok {
		t.Error("Expected 'text' property in input schema")
	}
	// Check optional parameters
	if _, ok := props["delay"]; !ok {
		t.Error("Expected 'delay' property in input schema")
	}
	if _, ok := props["timeout"]; !ok {
		t.Error("Expected 'timeout' property in input schema")
	}

	// Verify required fields
	required := schema.Required
	foundSessionId := false
	foundSelector := false
	foundText := false
	for _, r := range required {
		switch r {
		case "sessionId":
			foundSessionId = true
		case "selector":
			foundSelector = true
		case "text":
			foundText = true
		}
	}
	if !foundSessionId {
		t.Error("Expected 'sessionId' to be in required properties")
	}
	// selector and ref are mutually exclusive, so neither is required by the schema
	if foundSelector {
		t.Error("Expected 'selector' to be optional now that 'ref' can replace it")
	}
	if _, ok := props["ref"]; !ok {
		t.Error("Expected 'ref' property in input schema")
	}
	if !foundText {
		t.Error("Expected 'text' to be in required properties")
	}
	assertParamDescription(t, props, "delay", "from 0 to 1000", "(default: 0)")
	assertParamRange(t, props, "delay", 0, 1000)
}

// TestFillTool tests the fill tool definition.
func TestFillTool(t *testing.T) {
	tool := FillTool()

	if tool.Name != "fill" {
		t.Errorf("Expected tool name 'fill', got '%s'", tool.Name)
	}

	if tool.Description == "" {
		t.Error("Tool description should not be empty")
	}

	schema := tool.InputSchema
	props := schema.Properties
	if props == nil {
		t.Fatal("Input schema properties should not be nil")
	}

	// Check required parameters
	if _, ok := props["sessionId"]; !ok {
		t.Error("Expected 'sessionId' property in input schema")
	}
	if _, ok := props["selector"]; !ok {
		t.Error("Expected 'selector' property in input schema")
	}
	if _, ok := props["value"]; !ok {
		t.Error("Expected 'value' property in input schema")
	}
	// Check optional parameters
	if _, ok := props["timeout"]; !ok {
		t.Error("Expected 'timeout' property in input schema")
	}

	// Verify required fields
	required := schema.Required
	foundSessionId := false
	foundSelector := false
	foundValue := false
	for _, r := range required {
		switch r {
		case "sessionId":
			foundSessionId = true
		case "selector":
			foundSelector = true
		case "value":
			foundValue = true
		}
	}
	if !foundSessionId {
		t.Error("Expected 'sessionId' to be in required properties")
	}
	// selector and ref are mutually exclusive, so neither is required by the schema
	if foundSelector {
		t.Error("Expected 'selector' to be optional now that 'ref' can replace it")
	}
	if _, ok := props["ref"]; !ok {
		t.Error("Expected 'ref' property in input schema")
	}
	if !foundValue {
		t.Error("Expected 'value' to be in required properties")
	}
}

// TestSelectOptionTool tests the select_option tool definition.
func TestSelectOptionTool(t *testing.T) {
	tool := SelectOptionTool()

	if tool.Name != "select_option" {
		t.Errorf("Expected tool name 'select_option', got '%s'", tool.Name)
	}

	if tool.Description == "" {
		t.Error("Tool description should not be empty")
	}

	schema := tool.InputSchema
	props := schema.Properties
	if props == nil {
		t.Fatal("Input schema properties should not be nil")
	}

	// Check required parameters
	if _, ok := props["sessionId"]; !ok {
		t.Error("Expected 'sessionId' property in input schema")
	}
	if _, ok := props["selector"]; !ok {
		t.Error("Expected 'selector' property in input schema")
	}
	if _, ok := props["value"]; !ok {
		t.Error("Expected 'value' property in input schema")
	}
	// Check optional parameters
	if _, ok := props["selectBy"]; !ok {
		t.Error("Expected 'selectBy' property in input schema")
	}
	if _, ok := props["timeout"]; !ok {
		t.Error("Expected 'timeout' property in input schema")
	}

	// Verify required fields
	required := schema.Required
	foundSessionId := false
	foundSelector := false
	foundValue := false
	for _, r := range required {
		switch r {
		case "sessionId":
			foundSessionId = true
		case "selector":
			foundSelector = true
		case "value":
			foundValue = true
		}
	}
	if !foundSessionId {
		t.Error("Expected 'sessionId' to be in required properties")
	}
	// selector and ref are mutually exclusive, so neither is required by the schema
	if foundSelector {
		t.Error("Expected 'selector' to be optional now that 'ref' can replace it")
	}
	if _, ok := props["ref"]; !ok {
		t.Error("Expected 'ref' property in input schema")
	}
	if !foundValue {
		t.Error("Expected 'value' to be in required properties")
	}
}

// TestHoverTool tests the hover tool definition.
func TestHoverTool(t *testing.T) {
	tool := HoverTool()

	if tool.Name != "hover" {
		t.Errorf("Expected tool name 'hover', got '%s'", tool.Name)
	}

	if tool.Description == "" {
		t.Error("Tool description should not be empty")
	}

	schema := tool.InputSchema
	props := schema.Properties
	if props == nil {
		t.Fatal("Input schema properties should not be nil")
	}

	// Check required parameters
	if _, ok := props["sessionId"]; !ok {
		t.Error("Expected 'sessionId' property in input schema")
	}
	if _, ok := props["selector"]; !ok {
		t.Error("Expected 'selector' property in input schema")
	}
	// Check optional parameters
	if _, ok := props["timeout"]; !ok {
		t.Error("Expected 'timeout' property in input schema")
	}

	// Verify required fields
	required := schema.Required
	foundSessionId := false
	foundSelector := false
	for _, r := range required {
		switch r {
		case "sessionId":
			foundSessionId = true
		case "selector":
			foundSelector = true
		}
	}
	if !foundSessionId {
		t.Error("Expected 'sessionId' to be in required properties")
	}
	// selector and ref are mutually exclusive, so neither is required by the schema
	if foundSelector {
		t.Error("Expected 'selector' to be optional now that 'ref' can replace it")
	}
	if _, ok := props["ref"]; !ok {
		t.Error("Expected 'ref' property in input schema")
	}
}

// TestPressKeyTool tests the press_key tool definition.
func TestPressKeyTool(t *testing.T) {
	tool := PressKeyTool()

	if tool.Name != "press_key" {
		t.Errorf("Expected tool name 'press_key', got '%s'", tool.Name)
	}

	if tool.Description == "" {
		t.Error("Tool description should not be empty")
	}

	schema := tool.InputSchema
	props := schema.Properties
	if props == nil {
		t.Fatal("Input schema properties should not be nil")
	}

	// Check required parameters
	if _, ok := props["sessionId"]; !ok {
		t.Error("Expected 'sessionId' property in input schema")
	}
	if _, ok := props["key"]; !ok {
		t.Error("Expected 'key' property in input schema")
	}
	// Check optional parameters
	if _, ok := props["selector"]; !ok {
		t.Error("Expected 'selector' property in input schema")
	}
	if _, ok := props["modifiers"]; !ok {
		t.Error("Expected 'modifiers' property in input schema")
	}
	if _, ok := props["timeout"]; !ok {
		t.Error("Expected 'timeout' property in input schema")
	}

	// Verify required fields
	required := schema.Required
	foundSessionId := false
	foundKey := false
	for _, r := range required {
		switch r {
		case "sessionId":
			foundSessionId = true
		case "key":
			foundKey = true
		}
	}
	if !foundSessionId {
		t.Error("Expected 'sessionId' to be in required properties")
	}
	if !foundKey {
		t.Error("Expected 'key' to be in required properties")
	}
	assertParamDescription(t, props, "ref", refParamDescription(), "at most one of selector or ref")
}

// TestClickHandler tests the click handler.
func TestClickHandler(t *testing.T) {
	tests := []struct {
		name           string
		arguments      map[string]any
		getSessionFunc func(browserSessionID string) (*session.BrowserSession, bool)
		expectError    bool
		expectedResult string
	}{
		{
			name: "missing sessionId",
			arguments: map[string]any{
				"selector": "#button",
			},
			expectError:    true,
			expectedResult: "sessionId is required",
		},
		{
			name: "empty sessionId",
			arguments: map[string]any{
				"sessionId": "",
				"selector":  "#button",
			},
			expectError:    true,
			expectedResult: "sessionId is required",
		},
		{
			name: "missing selector",
			arguments: map[string]any{
				"sessionId": "sess-123",
			},
			expectError:    true,
			expectedResult: "[-32602] Invalid parameters (parameter: selector, ref)",
		},
		{
			name: "empty selector",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"selector":  "",
			},
			expectError:    true,
			expectedResult: "[-32602] Invalid parameters (parameter: selector, ref)",
		},
		{
			name: "both selector and ref",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"selector":  "#button",
				"ref":       "e3",
			},
			expectError:    true,
			expectedResult: "[-32602] Invalid parameters (parameter: selector, ref) (reason: provide exactly one of selector or ref, not both)",
		},
		{
			name: "neither selector nor ref",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"selector":  "",
				"ref":       "",
			},
			expectError:    true,
			expectedResult: "[-32602] Invalid parameters (parameter: selector, ref) (reason: exactly one of selector or ref is required)",
		},
		{
			name: "bad clickCount 0",
			arguments: map[string]any{
				"sessionId":  "sess-123",
				"selector":   "#button",
				"clickCount": float64(0),
			},
			expectError:    true,
			expectedResult: "[-32602] Invalid parameters (parameter: clickCount) (reason: clickCount must be a whole number from 1 to 3)",
		},
		{
			name: "bad clickCount 4",
			arguments: map[string]any{
				"sessionId":  "sess-123",
				"selector":   "#button",
				"clickCount": float64(4),
			},
			expectError:    true,
			expectedResult: "[-32602] Invalid parameters (parameter: clickCount) (reason: clickCount must be a whole number from 1 to 3)",
		},
		{
			name: "bad clickCount 1.5",
			arguments: map[string]any{
				"sessionId":  "sess-123",
				"selector":   "#button",
				"clickCount": float64(1.5),
			},
			expectError:    true,
			expectedResult: "[-32602] Invalid parameters (parameter: clickCount) (reason: clickCount must be a whole number from 1 to 3)",
		},
		{
			name: "bad clickCount 2 as a string",
			arguments: map[string]any{
				"sessionId":  "sess-123",
				"selector":   "#button",
				"clickCount": "2",
			},
			expectError:    true,
			expectedResult: "[-32602] Invalid parameters (parameter: clickCount) (reason: clickCount must be a whole number from 1 to 3)",
		},
		{
			name: "bad button",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"selector":  "#button",
				"button":    "back",
			},
			expectError:    true,
			expectedResult: "[-32602] Invalid parameters (parameter: button) (reason: button must be one of left, right, middle)",
		},
		{
			name: "session not found",
			arguments: map[string]any{
				"sessionId": "sess-invalid",
				"selector":  "#button",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				return nil, false
			},
			expectError:    true,
			expectedResult: "[-32001] Session not found",
		},
		{
			name: "nil page in session",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"selector":  "#button",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				return createInteractionSessionWithMockPage(nil), true
			},
			expectError:    true,
			expectedResult: "no active page in session",
		},
		{
			name: "successful click",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"selector":  "#button",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				loc := &mockLocator{
					clickFunc: func(opts playwright.LocatorClickOptions) error {
						return nil
					},
				}
				page := &mockInteractionPage{
					locatorFunc: func(selector string, opts ...playwright.PageLocatorOptions) playwright.Locator {
						return loc
					},
				}
				return createInteractionSessionWithMockPage(page), true
			},
			expectError:    false,
			expectedResult: "Clicked element: #button",
		},
		{
			name: "successful click with options",
			arguments: map[string]any{
				"sessionId":  "sess-123",
				"selector":   "#button",
				"button":     "right",
				"clickCount": float64(2),
				"timeout":    float64(5000),
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				loc := &mockLocator{
					clickFunc: func(opts playwright.LocatorClickOptions) error {
						if opts.Button == nil || *opts.Button != *playwright.MouseButtonRight {
							return errors.New("expected right button")
						}
						if opts.ClickCount == nil || *opts.ClickCount != 2 {
							return errors.New("expected clickCount 2")
						}
						if opts.Timeout == nil || *opts.Timeout != 5000 {
							return errors.New("expected timeout 5000")
						}
						return nil
					},
				}
				page := &mockInteractionPage{
					locatorFunc: func(selector string, opts ...playwright.PageLocatorOptions) playwright.Locator {
						return loc
					},
				}
				return createInteractionSessionWithMockPage(page), true
			},
			expectError:    false,
			expectedResult: "Clicked element: #button",
		},
		{
			name: "click timeout error",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"selector":  "#button",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				loc := &mockLocator{
					clickFunc: func(opts playwright.LocatorClickOptions) error {
						return errors.New("timeout exceeded")
					},
				}
				page := &mockInteractionPage{
					locatorFunc: func(selector string, opts ...playwright.PageLocatorOptions) playwright.Locator {
						return loc
					},
				}
				return createInteractionSessionWithMockPage(page), true
			},
			expectError:    true,
			expectedResult: "[-32003] Operation timed out",
		},
		{
			name: "click element not found error",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"selector":  "#nonexistent",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				loc := &mockLocator{
					clickFunc: func(opts playwright.LocatorClickOptions) error {
						return errors.New("no element matches selector")
					},
				}
				page := &mockInteractionPage{
					locatorFunc: func(selector string, opts ...playwright.PageLocatorOptions) playwright.Locator {
						return loc
					},
				}
				return createInteractionSessionWithMockPage(page), true
			},
			expectError:    true,
			expectedResult: "[-32002] Element not found",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mgr := &mockSessionManager{
				getSessionFunc: tt.getSessionFunc,
			}

			handler := ClickHandler(mgr, DefaultTimeoutConfig(), nil)
			req := mcp.CallToolRequest{}
			req.Params.Name = "click"
			req.Params.Arguments = tt.arguments

			result, err := handler(context.Background(), req)
			if err != nil {
				t.Fatalf("Unexpected error: %v", err)
			}

			text := extractTextContent(result.Content)
			if tt.expectError {
				if !result.IsError {
					t.Errorf("Expected error result, got success: %s", text)
				}
				if !strings.Contains(text, tt.expectedResult) {
					t.Errorf("Expected error containing '%s', got '%s'", tt.expectedResult, text)
				}
			} else {
				if result.IsError {
					t.Errorf("Expected success result, got error: %s", text)
				}
				if !strings.Contains(text, tt.expectedResult) {
					t.Errorf("Expected result containing '%s', got '%s'", tt.expectedResult, text)
				}
			}
		})
	}

	// clickResult runs a successful click on #button with extra arguments.
	clickResult := func(t *testing.T, extra map[string]any) *mcp.CallToolResult {
		t.Helper()
		page := &mockInteractionPage{
			locatorFunc: func(string, ...playwright.PageLocatorOptions) playwright.Locator {
				return &mockLocator{clickFunc: func(playwright.LocatorClickOptions) error { return nil }}
			},
		}
		sess := createInteractionSessionWithMockPage(page)
		sess.ConsoleLogs = session.NewConsoleLogBuffer(0)
		mgr := &mockSessionManager{getSessionFunc: func(string) (*session.BrowserSession, bool) { return sess, true }}
		args := map[string]any{"sessionId": "sess-123", "selector": "#button"}
		for k, v := range extra {
			args[k] = v
		}
		result, err := ClickHandler(mgr, DefaultTimeoutConfig(), nil)(context.Background(), mcp.CallToolRequest{
			Params: mcp.CallToolParams{Name: "click", Arguments: args},
		})
		if err != nil || result.IsError {
			t.Fatalf("click failed: %v %s", err, extractTextContent(result.Content))
		}
		return result
	}

	t.Run("text begins with the action line and carries the summary", func(t *testing.T) {
		text := extractTextContent(clickResult(t, nil).Content)
		line, summaryJSON, ok := strings.Cut(text, "\n")
		if !ok || line != "Clicked element: #button" {
			t.Fatalf("Expected 'Clicked element: #button' then a newline, got %q", text)
		}
		var summary stateSummary
		if err := json.Unmarshal([]byte(summaryJSON), &summary); err != nil {
			t.Fatalf("Expected summary JSON after the line: %v\n%s", err, summaryJSON)
		}
		if summary.Action != "click" || summary.Target != "#button" || summary.URL != "https://example.com/" {
			t.Errorf("Unexpected summary: %+v", summary)
		}
	})

	t.Run("without includeSnapshot there is one content block", func(t *testing.T) {
		result := clickResult(t, nil)
		if len(result.Content) != 1 {
			t.Errorf("Expected 1 content block, got %d", len(result.Content))
		}
		result = clickResult(t, map[string]any{"includeSnapshot": false})
		if len(result.Content) != 1 {
			t.Errorf("Expected 1 content block with includeSnapshot false, got %d", len(result.Content))
		}
	})

	t.Run("includeSnapshot appends the snapshot as a second block", func(t *testing.T) {
		result := clickResult(t, map[string]any{"includeSnapshot": true})
		if len(result.Content) != 2 {
			t.Fatalf("Expected 2 content blocks, got %d", len(result.Content))
		}
		snapshot, _ := mcp.AsTextContent(result.Content[1])
		if snapshot.Text != `- button "Go" [ref=e2]` {
			t.Errorf("Second block = %q, want the snapshot", snapshot.Text)
		}
		if first := extractTextContent(result.Content); !strings.HasPrefix(first, "Clicked element: #button\n{") {
			t.Errorf("First block should stay the line and summary, got %q", first)
		}
	})

	// snapshotClick clicks #button on a page whose snapshot is canned.
	snapshotClick := func(t *testing.T, rc *ResponseConfig, snapshotFunc func(playwright.PageAriaSnapshotOptions) (string, error)) *mcp.CallToolResult {
		t.Helper()
		page := &mockInteractionPage{
			locatorFunc: func(string, ...playwright.PageLocatorOptions) playwright.Locator {
				return &mockLocator{clickFunc: func(playwright.LocatorClickOptions) error { return nil }}
			},
			snapshotFunc: snapshotFunc,
		}
		mgr := &mockSessionManager{getSessionFunc: func(string) (*session.BrowserSession, bool) {
			return createInteractionSessionWithMockPage(page), true
		}}
		result, err := ClickHandler(mgr, DefaultTimeoutConfig(), rc)(context.Background(), mcp.CallToolRequest{
			Params: mcp.CallToolParams{Name: "click", Arguments: map[string]any{
				"sessionId": "sess-123", "selector": "#button", "includeSnapshot": true,
			}},
		})
		if err != nil || result.IsError {
			t.Fatalf("click failed: %v %s", err, extractTextContent(result.Content))
		}
		return result
	}

	t.Run("includeSnapshot over budget is cut with a notice", func(t *testing.T) {
		long := strings.Repeat(`- listitem "Item" [ref=e1]`+"\n", 50)
		result := snapshotClick(t, &ResponseConfig{MaxResponseChars: 100}, func(playwright.PageAriaSnapshotOptions) (string, error) {
			return long, nil
		})
		if len(result.Content) != 3 {
			t.Fatalf("Expected summary, snapshot, and notice blocks, got %d", len(result.Content))
		}
		snapshot, _ := mcp.AsTextContent(result.Content[1])
		notice, _ := mcp.AsTextContent(result.Content[2])
		if snapshot.Text != long[:100] {
			t.Errorf("Snapshot block = %q, want the first 100 characters", snapshot.Text)
		}
		want := "[truncated: " + strconv.Itoa(len(long)-100) + " more characters; call get_accessibility_tree with offset=100]"
		if notice.Text != want {
			t.Errorf("Notice = %q, want %q", notice.Text, want)
		}
	})

	t.Run("includeSnapshot failure keeps the action's success", func(t *testing.T) {
		result := snapshotClick(t, nil, func(playwright.PageAriaSnapshotOptions) (string, error) {
			return "", errors.New("target closed")
		})
		if len(result.Content) != 2 {
			t.Fatalf("Expected 2 content blocks, got %d", len(result.Content))
		}
		block, _ := mcp.AsTextContent(result.Content[1])
		if !strings.HasPrefix(block.Text, "[snapshot unavailable: [-32603]") {
			t.Errorf("Second block = %q", block.Text)
		}
	})
}

// TestTypeHandler tests the type handler.
func TestTypeHandler(t *testing.T) {
	tests := []struct {
		name           string
		arguments      map[string]any
		getSessionFunc func(browserSessionID string) (*session.BrowserSession, bool)
		expectError    bool
		expectedResult string
	}{
		{
			name: "missing sessionId",
			arguments: map[string]any{
				"selector": "#input",
				"text":     "hello",
			},
			expectError:    true,
			expectedResult: "sessionId is required",
		},
		{
			name: "missing selector",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"text":      "hello",
			},
			expectError:    true,
			expectedResult: "[-32602] Invalid parameters (parameter: selector, ref)",
		},
		{
			name: "bad delay -1",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"selector":  "#input",
				"text":      "hello",
				"delay":     float64(-1),
			},
			expectError:    true,
			expectedResult: "[-32602] Invalid parameters (parameter: delay) (reason: delay must be a whole number from 0 to 1000)",
		},
		{
			name: "bad delay 1001",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"selector":  "#input",
				"text":      "hello",
				"delay":     float64(1001),
			},
			expectError:    true,
			expectedResult: "[-32602] Invalid parameters (parameter: delay) (reason: delay must be a whole number from 0 to 1000)",
		},
		{
			name: "bad delay 2.5",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"selector":  "#input",
				"text":      "hello",
				"delay":     float64(2.5),
			},
			expectError:    true,
			expectedResult: "[-32602] Invalid parameters (parameter: delay) (reason: delay must be a whole number from 0 to 1000)",
		},
		{
			name: "missing text",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"selector":  "#input",
			},
			expectError:    true,
			expectedResult: "text is required",
		},
		{
			name: "session not found",
			arguments: map[string]any{
				"sessionId": "sess-invalid",
				"selector":  "#input",
				"text":      "hello",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				return nil, false
			},
			expectError:    true,
			expectedResult: "[-32001] Session not found",
		},
		{
			name: "nil page in session",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"selector":  "#input",
				"text":      "hello",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				return createInteractionSessionWithMockPage(nil), true
			},
			expectError:    true,
			expectedResult: "no active page in session",
		},
		{
			name: "successful type",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"selector":  "#input",
				"text":      "hello world",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				loc := &mockLocator{
					pressSequentiallyFunc: func(text string, opts playwright.LocatorPressSequentiallyOptions) error {
						if text != "hello world" {
							return errors.New("unexpected text")
						}
						return nil
					},
				}
				page := &mockInteractionPage{
					locatorFunc: func(selector string, opts ...playwright.PageLocatorOptions) playwright.Locator {
						return loc
					},
				}
				return createInteractionSessionWithMockPage(page), true
			},
			expectError:    false,
			expectedResult: "Typed text into element: #input",
		},
		{
			name: "type with delay option",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"selector":  "#input",
				"text":      "test",
				"delay":     float64(100),
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				loc := &mockLocator{
					pressSequentiallyFunc: func(text string, opts playwright.LocatorPressSequentiallyOptions) error {
						if opts.Delay == nil || *opts.Delay != 100 {
							return errors.New("expected delay 100")
						}
						return nil
					},
				}
				page := &mockInteractionPage{
					locatorFunc: func(selector string, opts ...playwright.PageLocatorOptions) playwright.Locator {
						return loc
					},
				}
				return createInteractionSessionWithMockPage(page), true
			},
			expectError:    false,
			expectedResult: "Typed text into element: #input",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mgr := &mockSessionManager{
				getSessionFunc: tt.getSessionFunc,
			}

			handler := TypeHandler(mgr, DefaultTimeoutConfig(), nil)
			req := mcp.CallToolRequest{}
			req.Params.Name = "type"
			req.Params.Arguments = tt.arguments

			result, err := handler(context.Background(), req)
			if err != nil {
				t.Fatalf("Unexpected error: %v", err)
			}

			text := extractTextContent(result.Content)
			if tt.expectError {
				if !result.IsError {
					t.Errorf("Expected error result, got success: %s", text)
				}
				if !strings.Contains(text, tt.expectedResult) {
					t.Errorf("Expected error containing '%s', got '%s'", tt.expectedResult, text)
				}
			} else {
				if result.IsError {
					t.Errorf("Expected success result, got error: %s", text)
				}
				if !strings.Contains(text, tt.expectedResult) {
					t.Errorf("Expected result containing '%s', got '%s'", tt.expectedResult, text)
				}
			}
		})
	}
}

// TestFillHandler tests the fill handler.
func TestFillHandler(t *testing.T) {
	tests := []struct {
		name           string
		arguments      map[string]any
		getSessionFunc func(browserSessionID string) (*session.BrowserSession, bool)
		expectError    bool
		expectedResult string
	}{
		{
			name: "missing sessionId",
			arguments: map[string]any{
				"selector": "#input",
				"value":    "test value",
			},
			expectError:    true,
			expectedResult: "sessionId is required",
		},
		{
			name: "missing selector",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"value":     "test value",
			},
			expectError:    true,
			expectedResult: "[-32602] Invalid parameters (parameter: selector, ref)",
		},
		{
			name: "session not found",
			arguments: map[string]any{
				"sessionId": "sess-invalid",
				"selector":  "#input",
				"value":     "test value",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				return nil, false
			},
			expectError:    true,
			expectedResult: "[-32001] Session not found",
		},
		{
			name: "nil page in session",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"selector":  "#input",
				"value":     "test value",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				return createInteractionSessionWithMockPage(nil), true
			},
			expectError:    true,
			expectedResult: "no active page in session",
		},
		{
			name: "successful fill",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"selector":  "#input",
				"value":     "test value",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				loc := &mockLocator{
					fillFunc: func(value string, opts playwright.LocatorFillOptions) error {
						if value != "test value" {
							return errors.New("unexpected value")
						}
						return nil
					},
				}
				page := &mockInteractionPage{
					locatorFunc: func(selector string, opts ...playwright.PageLocatorOptions) playwright.Locator {
						return loc
					},
				}
				return createInteractionSessionWithMockPage(page), true
			},
			expectError:    false,
			expectedResult: "Filled element: #input",
		},
		{
			name: "fill with empty value (clear input)",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"selector":  "#input",
				"value":     "",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				loc := &mockLocator{
					fillFunc: func(value string, opts playwright.LocatorFillOptions) error {
						if value != "" {
							return errors.New("expected empty value")
						}
						return nil
					},
				}
				page := &mockInteractionPage{
					locatorFunc: func(selector string, opts ...playwright.PageLocatorOptions) playwright.Locator {
						return loc
					},
				}
				return createInteractionSessionWithMockPage(page), true
			},
			expectError:    false,
			expectedResult: "Filled element: #input",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mgr := &mockSessionManager{
				getSessionFunc: tt.getSessionFunc,
			}

			handler := FillHandler(mgr, DefaultTimeoutConfig(), nil)
			req := mcp.CallToolRequest{}
			req.Params.Name = "fill"
			req.Params.Arguments = tt.arguments

			result, err := handler(context.Background(), req)
			if err != nil {
				t.Fatalf("Unexpected error: %v", err)
			}

			text := extractTextContent(result.Content)
			if tt.expectError {
				if !result.IsError {
					t.Errorf("Expected error result, got success: %s", text)
				}
				if !strings.Contains(text, tt.expectedResult) {
					t.Errorf("Expected error containing '%s', got '%s'", tt.expectedResult, text)
				}
			} else {
				if result.IsError {
					t.Errorf("Expected success result, got error: %s", text)
				}
				if !strings.Contains(text, tt.expectedResult) {
					t.Errorf("Expected result containing '%s', got '%s'", tt.expectedResult, text)
				}
			}
		})
	}
}

// TestSelectOptionHandler tests the select_option handler.
func TestSelectOptionHandler(t *testing.T) {
	tests := []struct {
		name           string
		arguments      map[string]any
		getSessionFunc func(browserSessionID string) (*session.BrowserSession, bool)
		expectError    bool
		expectedResult string
	}{
		{
			name: "missing sessionId",
			arguments: map[string]any{
				"selector": "#select",
				"value":    "option1",
			},
			expectError:    true,
			expectedResult: "sessionId is required",
		},
		{
			name: "missing selector",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"value":     "option1",
			},
			expectError:    true,
			expectedResult: "[-32602] Invalid parameters (parameter: selector, ref)",
		},
		{
			name: "missing value",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"selector":  "#select",
			},
			expectError:    true,
			expectedResult: "value is required",
		},
		{
			name: "session not found",
			arguments: map[string]any{
				"sessionId": "sess-invalid",
				"selector":  "#select",
				"value":     "option1",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				return nil, false
			},
			expectError:    true,
			expectedResult: "[-32001] Session not found",
		},
		{
			name: "nil page in session",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"selector":  "#select",
				"value":     "option1",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				return createInteractionSessionWithMockPage(nil), true
			},
			expectError:    true,
			expectedResult: "no active page in session",
		},
		{
			name: "successful select by value",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"selector":  "#select",
				"value":     "option1",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				loc := &mockLocator{
					selectOptionFunc: func(values playwright.SelectOptionValues, opts playwright.LocatorSelectOptionOptions) ([]string, error) {
						if values.Values == nil || len(*values.Values) != 1 || (*values.Values)[0] != "option1" {
							return nil, errors.New("expected value option1")
						}
						return []string{"option1"}, nil
					},
				}
				page := &mockInteractionPage{
					locatorFunc: func(selector string, opts ...playwright.PageLocatorOptions) playwright.Locator {
						return loc
					},
				}
				return createInteractionSessionWithMockPage(page), true
			},
			expectError:    false,
			expectedResult: "Selected option 'option1' by value",
		},
		{
			name: "successful select by label",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"selector":  "#select",
				"value":     "Option One",
				"selectBy":  "label",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				loc := &mockLocator{
					selectOptionFunc: func(values playwright.SelectOptionValues, opts playwright.LocatorSelectOptionOptions) ([]string, error) {
						if values.Labels == nil || len(*values.Labels) != 1 || (*values.Labels)[0] != "Option One" {
							return nil, errors.New("expected label Option One")
						}
						return []string{"option1"}, nil
					},
				}
				page := &mockInteractionPage{
					locatorFunc: func(selector string, opts ...playwright.PageLocatorOptions) playwright.Locator {
						return loc
					},
				}
				return createInteractionSessionWithMockPage(page), true
			},
			expectError:    false,
			expectedResult: "Selected option 'option1' by label",
		},
		{
			name: "successful select by index",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"selector":  "#select",
				"value":     "2",
				"selectBy":  "index",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				loc := &mockLocator{
					selectOptionFunc: func(values playwright.SelectOptionValues, opts playwright.LocatorSelectOptionOptions) ([]string, error) {
						if values.Indexes == nil || len(*values.Indexes) != 1 || (*values.Indexes)[0] != 2 {
							return nil, errors.New("expected index 2")
						}
						return []string{"option3"}, nil
					},
				}
				page := &mockInteractionPage{
					locatorFunc: func(selector string, opts ...playwright.PageLocatorOptions) playwright.Locator {
						return loc
					},
				}
				return createInteractionSessionWithMockPage(page), true
			},
			expectError:    false,
			expectedResult: "Selected option 'option3' by index",
		},
		{
			name: "invalid index value",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"selector":  "#select",
				"value":     "not-a-number",
				"selectBy":  "index",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				loc := &mockLocator{}
				page := &mockInteractionPage{
					locatorFunc: func(selector string, opts ...playwright.PageLocatorOptions) playwright.Locator {
						return loc
					},
				}
				return createInteractionSessionWithMockPage(page), true
			},
			expectError:    true,
			expectedResult: "Invalid index value",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mgr := &mockSessionManager{
				getSessionFunc: tt.getSessionFunc,
			}

			handler := SelectOptionHandler(mgr, DefaultTimeoutConfig(), nil)
			req := mcp.CallToolRequest{}
			req.Params.Name = "select_option"
			req.Params.Arguments = tt.arguments

			result, err := handler(context.Background(), req)
			if err != nil {
				t.Fatalf("Unexpected error: %v", err)
			}

			text := extractTextContent(result.Content)
			if tt.expectError {
				if !result.IsError {
					t.Errorf("Expected error result, got success: %s", text)
				}
				if !strings.Contains(text, tt.expectedResult) {
					t.Errorf("Expected error containing '%s', got '%s'", tt.expectedResult, text)
				}
			} else {
				if result.IsError {
					t.Errorf("Expected success result, got error: %s", text)
				}
				if !strings.Contains(text, tt.expectedResult) {
					t.Errorf("Expected result containing '%s', got '%s'", tt.expectedResult, text)
				}
			}
		})
	}
}

// TestHoverHandler tests the hover handler.
func TestHoverHandler(t *testing.T) {
	tests := []struct {
		name           string
		arguments      map[string]any
		getSessionFunc func(browserSessionID string) (*session.BrowserSession, bool)
		expectError    bool
		expectedResult string
	}{
		{
			name: "missing sessionId",
			arguments: map[string]any{
				"selector": "#element",
			},
			expectError:    true,
			expectedResult: "sessionId is required",
		},
		{
			name: "missing selector",
			arguments: map[string]any{
				"sessionId": "sess-123",
			},
			expectError:    true,
			expectedResult: "[-32602] Invalid parameters (parameter: selector, ref)",
		},
		{
			name: "session not found",
			arguments: map[string]any{
				"sessionId": "sess-invalid",
				"selector":  "#element",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				return nil, false
			},
			expectError:    true,
			expectedResult: "[-32001] Session not found",
		},
		{
			name: "nil page in session",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"selector":  "#element",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				return createInteractionSessionWithMockPage(nil), true
			},
			expectError:    true,
			expectedResult: "no active page in session",
		},
		{
			name: "successful hover",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"selector":  "#element",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				loc := &mockLocator{
					hoverFunc: func(opts playwright.LocatorHoverOptions) error {
						return nil
					},
				}
				page := &mockInteractionPage{
					locatorFunc: func(selector string, opts ...playwright.PageLocatorOptions) playwright.Locator {
						return loc
					},
				}
				return createInteractionSessionWithMockPage(page), true
			},
			expectError:    false,
			expectedResult: "Hovered over element: #element",
		},
		{
			name: "hover with timeout",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"selector":  "#element",
				"timeout":   float64(3000),
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				loc := &mockLocator{
					hoverFunc: func(opts playwright.LocatorHoverOptions) error {
						if opts.Timeout == nil || *opts.Timeout != 3000 {
							return errors.New("expected timeout 3000")
						}
						return nil
					},
				}
				page := &mockInteractionPage{
					locatorFunc: func(selector string, opts ...playwright.PageLocatorOptions) playwright.Locator {
						return loc
					},
				}
				return createInteractionSessionWithMockPage(page), true
			},
			expectError:    false,
			expectedResult: "Hovered over element: #element",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mgr := &mockSessionManager{
				getSessionFunc: tt.getSessionFunc,
			}

			handler := HoverHandler(mgr, DefaultTimeoutConfig(), nil)
			req := mcp.CallToolRequest{}
			req.Params.Name = "hover"
			req.Params.Arguments = tt.arguments

			result, err := handler(context.Background(), req)
			if err != nil {
				t.Fatalf("Unexpected error: %v", err)
			}

			text := extractTextContent(result.Content)
			if tt.expectError {
				if !result.IsError {
					t.Errorf("Expected error result, got success: %s", text)
				}
				if !strings.Contains(text, tt.expectedResult) {
					t.Errorf("Expected error containing '%s', got '%s'", tt.expectedResult, text)
				}
			} else {
				if result.IsError {
					t.Errorf("Expected success result, got error: %s", text)
				}
				if !strings.Contains(text, tt.expectedResult) {
					t.Errorf("Expected result containing '%s', got '%s'", tt.expectedResult, text)
				}
			}
		})
	}
}

// TestPressKeyHandler tests the press_key handler.
func TestPressKeyHandler(t *testing.T) {
	tests := []struct {
		name           string
		arguments      map[string]any
		getSessionFunc func(browserSessionID string) (*session.BrowserSession, bool)
		expectError    bool
		expectedResult string
	}{
		{
			name: "missing sessionId",
			arguments: map[string]any{
				"key": "Enter",
			},
			expectError:    true,
			expectedResult: "sessionId is required",
		},
		{
			name: "missing key",
			arguments: map[string]any{
				"sessionId": "sess-123",
			},
			expectError:    true,
			expectedResult: "key is required",
		},
		{
			name: "session not found",
			arguments: map[string]any{
				"sessionId": "sess-invalid",
				"key":       "Enter",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				return nil, false
			},
			expectError:    true,
			expectedResult: "[-32001] Session not found",
		},
		{
			name: "nil page in session",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"key":       "Enter",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				return createInteractionSessionWithMockPage(nil), true
			},
			expectError:    true,
			expectedResult: "no active page in session",
		},
		{
			name: "successful press key on page (no selector)",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"key":       "Enter",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				keyboard := &mockKeyboard{
					pressFunc: func(key string, opts ...playwright.KeyboardPressOptions) error {
						if key != "Enter" {
							return errors.New("expected key Enter")
						}
						return nil
					},
				}
				page := &mockInteractionPage{
					keyboardFunc: func() playwright.Keyboard {
						return keyboard
					},
				}
				return createInteractionSessionWithMockPage(page), true
			},
			expectError:    false,
			expectedResult: "Pressed key 'Enter'",
		},
		{
			name: "successful press key on element (with selector)",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"key":       "Tab",
				"selector":  "#input",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				loc := &mockLocator{
					pressFunc: func(key string, opts playwright.LocatorPressOptions) error {
						if key != "Tab" {
							return errors.New("expected key Tab")
						}
						return nil
					},
				}
				page := &mockInteractionPage{
					locatorFunc: func(selector string, opts ...playwright.PageLocatorOptions) playwright.Locator {
						return loc
					},
				}
				return createInteractionSessionWithMockPage(page), true
			},
			expectError:    false,
			expectedResult: "Pressed key 'Tab' on element: #input",
		},
		{
			name: "press key combination",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"key":       "Control+a",
				"selector":  "#input",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				loc := &mockLocator{
					pressFunc: func(key string, opts playwright.LocatorPressOptions) error {
						if key != "Control+a" {
							return errors.New("expected key Control+a")
						}
						return nil
					},
				}
				page := &mockInteractionPage{
					locatorFunc: func(selector string, opts ...playwright.PageLocatorOptions) playwright.Locator {
						return loc
					},
				}
				return createInteractionSessionWithMockPage(page), true
			},
			expectError:    false,
			expectedResult: "Pressed key 'Control+a' on element: #input",
		},
		{
			name: "press key with modifiers array",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"key":       "a",
				"selector":  "#input",
				"modifiers": []interface{}{"Control", "Shift"},
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				loc := &mockLocator{
					pressFunc: func(key string, opts playwright.LocatorPressOptions) error {
						if key != "Control+Shift+a" {
							return errors.New("expected key Control+Shift+a, got " + key)
						}
						return nil
					},
				}
				page := &mockInteractionPage{
					locatorFunc: func(selector string, opts ...playwright.PageLocatorOptions) playwright.Locator {
						return loc
					},
				}
				return createInteractionSessionWithMockPage(page), true
			},
			expectError:    false,
			expectedResult: "Pressed key 'Control+Shift+a' on element: #input",
		},
		{
			name: "press key with single modifier",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"key":       "c",
				"modifiers": []interface{}{"Meta"},
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				keyboard := &mockKeyboard{
					pressFunc: func(key string, opts ...playwright.KeyboardPressOptions) error {
						if key != "Meta+c" {
							return errors.New("expected key Meta+c, got " + key)
						}
						return nil
					},
				}
				page := &mockInteractionPage{
					keyboardFunc: func() playwright.Keyboard {
						return keyboard
					},
				}
				return createInteractionSessionWithMockPage(page), true
			},
			expectError:    false,
			expectedResult: "Pressed key 'Meta+c'",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mgr := &mockSessionManager{
				getSessionFunc: tt.getSessionFunc,
			}

			handler := PressKeyHandler(mgr, DefaultTimeoutConfig(), nil)
			req := mcp.CallToolRequest{}
			req.Params.Name = "press_key"
			req.Params.Arguments = tt.arguments

			result, err := handler(context.Background(), req)
			if err != nil {
				t.Fatalf("Unexpected error: %v", err)
			}

			text := extractTextContent(result.Content)
			if tt.expectError {
				if !result.IsError {
					t.Errorf("Expected error result, got success: %s", text)
				}
				if !strings.Contains(text, tt.expectedResult) {
					t.Errorf("Expected error containing '%s', got '%s'", tt.expectedResult, text)
				}
			} else {
				if result.IsError {
					t.Errorf("Expected success result, got error: %s", text)
				}
				if !strings.Contains(text, tt.expectedResult) {
					t.Errorf("Expected result containing '%s', got '%s'", tt.expectedResult, text)
				}
			}
		})
	}
}

// TestHandleInteractionError tests the error classification logic.
func TestHandleInteractionError(t *testing.T) {
	tests := []struct {
		name         string
		err          error
		operation    string
		selector     string
		expectedCode string
		// locator is passed to handleInteractionError; nil when unset.
		locator playwright.Locator
	}{
		{
			name:         "timeout error",
			err:          errors.New("timeout exceeded waiting for element"),
			operation:    "click",
			selector:     "#button",
			expectedCode: "[-32003]",
		},
		{
			name:         "element not found",
			err:          errors.New("no element matches selector"),
			operation:    "click",
			selector:     "#button",
			expectedCode: "[-32002]",
		},
		{
			name:         "strict mode violation",
			err:          errors.New("strict mode violation: selector resolved to 3 elements"),
			operation:    "click",
			selector:     "button",
			expectedCode: "[-32002]",
		},
		{
			name:         "element not visible",
			err:          errors.New("element is not visible"),
			operation:    "hover",
			selector:     "#hidden",
			expectedCode: "[-32002]",
		},
		{
			name:         "element not attached",
			err:          errors.New("element is not attached to the DOM"),
			operation:    "fill",
			selector:     "#detached",
			expectedCode: "[-32002]",
		},
		{
			name:         "generic error uses interaction failed code",
			err:          errors.New("some other error"),
			operation:    "type",
			selector:     "#input",
			expectedCode: "[-32005]",
		},
		{
			name:         "malformed selector is an invalid parameter",
			err:          errors.New("playwright: Unknown engine \"nope\" while parsing selector nope=foo\nCall log:\n  - waiting for locator('nope=foo')"),
			operation:    "click",
			selector:     "nope=foo",
			expectedCode: "[-32602] Invalid parameters (parameter: selector) (reason: Unknown engine \"nope\" while parsing selector nope=foo)",
			locator:      &mockLocator{},
		},
		{
			name:         "strict mode violation on a selector naming a parse marker",
			err:          errors.New("playwright: strict mode violation: locator('text=Unknown engine') resolved to 2 elements:"),
			operation:    "click",
			selector:     "text=Unknown engine",
			expectedCode: "[-32002] Selector matched 2 elements",
			locator:      &mockLocator{},
		},
		{
			name:         "timeout on a selector naming a parse marker",
			err:          errors.New("playwright: timeout: Timeout 5000ms exceeded."),
			operation:    "click",
			selector:     "text=Malformed selector",
			expectedCode: "[-32003]",
			locator:      &mockLocator{},
		},
		{
			name:         "timeout after the locator resolved is not an element state",
			err:          errors.New("playwright: timeout: Timeout 500ms exceeded.\nCall log:\n  - waiting for locator('#q')\n    - locator resolved to <input id=\"q\"/>\n  - elementHandle.press(\"Enter\")"),
			operation:    "press_key",
			selector:     "#q",
			expectedCode: "[-32003]",
			locator:      &mockLocator{},
		},
		{
			name:         "call log echoing a state marker is not an element state",
			err:          errors.New("playwright: timeout: Timeout 500ms exceeded.\nCall log:\n  - waiting for locator('text=element is not visible')\n    - locator resolved to <div>element is not visible</div>"),
			operation:    "scroll",
			selector:     "text=element is not visible",
			expectedCode: "[-32003]",
			locator:      &mockLocator{},
		},
		{
			name:         "call log of an element that never became actionable",
			err:          errors.New("playwright: timeout: Timeout 500ms exceeded.\nCall log:\n  - waiting for locator('#feed')\n    - locator resolved to <div id=\"feed\"></div>\n    - element is not visible\n  - retrying scroll into view action"),
			operation:    "scroll",
			selector:     "#feed",
			expectedCode: "[-32002]",
			locator:      &mockLocator{},
		},
		{
			name:         "page script error is not a malformed selector",
			err:          errors.New("playwright: SyntaxError: Unexpected token '}'"),
			operation:    "scroll",
			selector:     "#feed",
			expectedCode: "[-32005]",
			locator:      &mockLocator{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := handleInteractionError(tt.err, tt.operation, tt.selector, tt.locator)
			text := extractTextContent(result.Content)
			if !strings.Contains(text, tt.expectedCode) {
				t.Errorf("Expected error code %s in result, got: %s", tt.expectedCode, text)
			}
		})
	}
}

// TestBuildClickOptions tests the click options builder.
func TestBuildClickOptions(t *testing.T) {
	tests := []struct {
		name      string
		args      map[string]any
		checkOpts func(opts playwright.LocatorClickOptions) error
	}{
		{
			name: "empty args",
			args: map[string]any{},
			checkOpts: func(opts playwright.LocatorClickOptions) error {
				if opts.Button != nil {
					return errors.New("expected nil button")
				}
				if opts.ClickCount != nil {
					return errors.New("expected nil clickCount")
				}
				if opts.Timeout != nil {
					return errors.New("expected nil timeout")
				}
				return nil
			},
		},
		{
			name: "with all options",
			args: map[string]any{
				"button":     "right",
				"clickCount": float64(2),
				"timeout":    float64(5000),
			},
			checkOpts: func(opts playwright.LocatorClickOptions) error {
				if opts.Button == nil || *opts.Button != *playwright.MouseButtonRight {
					return errors.New("expected right button")
				}
				if opts.ClickCount == nil || *opts.ClickCount != 2 {
					return errors.New("expected clickCount 2")
				}
				if opts.Timeout == nil || *opts.Timeout != 5000 {
					return errors.New("expected timeout 5000")
				}
				return nil
			},
		},
		{
			name: "double click",
			args: map[string]any{"clickCount": float64(2)},
			checkOpts: func(opts playwright.LocatorClickOptions) error {
				if opts.ClickCount == nil || *opts.ClickCount != 2 {
					return errors.New("expected clickCount 2")
				}
				return nil
			},
		},
		{
			name: "with middle button",
			args: map[string]any{
				"button": "middle",
			},
			checkOpts: func(opts playwright.LocatorClickOptions) error {
				if opts.Button == nil || *opts.Button != *playwright.MouseButtonMiddle {
					return errors.New("expected middle button")
				}
				return nil
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts, err := buildClickOptions(tt.args)
			if err != nil {
				t.Fatalf("buildClickOptions: %v", err)
			}
			if err := tt.checkOpts(opts); err != nil {
				t.Error(err)
			}
		})
	}
}

// TestBuildTypeOptions tests the type options builder.
func TestBuildTypeOptions(t *testing.T) {
	tests := []struct {
		name      string
		args      map[string]any
		checkOpts func(opts playwright.LocatorPressSequentiallyOptions) error
	}{
		{
			name: "empty args",
			args: map[string]any{},
			checkOpts: func(opts playwright.LocatorPressSequentiallyOptions) error {
				if opts.Delay != nil {
					return errors.New("expected nil delay")
				}
				if opts.Timeout != nil {
					return errors.New("expected nil timeout")
				}
				return nil
			},
		},
		{
			name: "zero delay",
			args: map[string]any{"delay": float64(0)},
			checkOpts: func(opts playwright.LocatorPressSequentiallyOptions) error {
				if opts.Delay == nil || *opts.Delay != 0 {
					return errors.New("expected delay 0")
				}
				return nil
			},
		},
		{
			name: "with delay and timeout",
			args: map[string]any{
				"delay":   float64(100),
				"timeout": float64(3000),
			},
			checkOpts: func(opts playwright.LocatorPressSequentiallyOptions) error {
				if opts.Delay == nil || *opts.Delay != 100 {
					return errors.New("expected delay 100")
				}
				if opts.Timeout == nil || *opts.Timeout != 3000 {
					return errors.New("expected timeout 3000")
				}
				return nil
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts, err := buildTypeOptions(tt.args)
			if err != nil {
				t.Fatalf("buildTypeOptions: %v", err)
			}
			if err := tt.checkOpts(opts); err != nil {
				t.Error(err)
			}
		})
	}
}

// TestBuildKeyWithModifiers tests the key with modifiers builder.
func TestBuildKeyWithModifiers(t *testing.T) {
	tests := []struct {
		name     string
		key      string
		args     map[string]any
		expected string
	}{
		{
			name:     "no modifiers",
			key:      "Enter",
			args:     map[string]any{},
			expected: "Enter",
		},
		{
			name:     "nil modifiers",
			key:      "Tab",
			args:     map[string]any{"modifiers": nil},
			expected: "Tab",
		},
		{
			name:     "empty modifiers array",
			key:      "a",
			args:     map[string]any{"modifiers": []interface{}{}},
			expected: "a",
		},
		{
			name:     "single modifier",
			key:      "c",
			args:     map[string]any{"modifiers": []interface{}{"Control"}},
			expected: "Control+c",
		},
		{
			name:     "multiple modifiers",
			key:      "a",
			args:     map[string]any{"modifiers": []interface{}{"Control", "Shift"}},
			expected: "Control+Shift+a",
		},
		{
			name:     "all modifiers",
			key:      "x",
			args:     map[string]any{"modifiers": []interface{}{"Control", "Shift", "Alt", "Meta"}},
			expected: "Control+Shift+Alt+Meta+x",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := buildKeyWithModifiers(tt.key, tt.args)
			if result != tt.expected {
				t.Errorf("Expected '%s', got '%s'", tt.expected, result)
			}
		})
	}
}

// TestElementActionError checks that an action on an element that matched but
// never became actionable is classified as [-32002] even after the call's
// deadline, while any other failure after the deadline is a timeout.
func TestElementActionError(t *testing.T) {
	expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	for _, tc := range []struct {
		name string
		ctx  context.Context
		err  error
		want string
	}{
		{"disabled element after the deadline", expired,
			errors.New("Timeout 500ms exceeded.\nCall log:\n  - waiting for locator('#off')\n  - locator resolved to <button disabled>Off</button>\n" +
				"  - attempting click action\n  - waiting for element to be visible, enabled and stable\n  - element is not enabled\n  - retrying click action"), "[-32002]"},
		{"covered element after the deadline", expired,
			errors.New("Timeout 500ms exceeded.\nCall log:\n  - locator resolved to <button>Go</button>\n  - attempting click action\n" +
				"  - element is visible, enabled and stable\n  - <div class=\"overlay\"></div> intercepts pointer events\n  - retrying click action"), "[-32002]"},
		{"covered element with the last retry cut short", expired,
			errors.New("Timeout 500ms exceeded.\nCall log:\n  - locator resolved to <button>Go</button>\n  - attempting click action\n" +
				"  - element is visible, enabled and stable\n  - <div class=\"overlay\"></div> intercepts pointer events\n  - retrying click action\n" +
				"  - waiting 500ms\n  - waiting for element to be visible, enabled and stable\n  - element is visible, enabled and stable\n  - scrolling into view if needed"), "[-32002]"},
		{"slow type after the deadline", expired,
			errors.New("Timeout 5000ms exceeded.\nCall log:\n  - waiting for locator('#q')\n  - locator resolved to <input id=\"q\"/>\n  - elementHandle.type(\"hello world\")"), "[-32003]"},
		{"element became actionable then timed out", expired,
			errors.New("Timeout 500ms exceeded.\nCall log:\n  - locator resolved to <button>Go</button>\n  - element is not stable\n  - retrying click action\n" +
				"  - element is visible, enabled and stable\n  - scrolling into view if needed\n  - performing click action"), "[-32003]"},
		{"slow type of text naming a state after the deadline", expired,
			errors.New("Timeout 5000ms exceeded.\nCall log:\n  - waiting for locator('#q')\n    - locator resolved to <input id=\"q\"/>\n" +
				"  - elementHandle.type(\"the element is not saved\")"), "[-32003]"},
		{"missing element after the deadline", expired,
			errors.New("Timeout 500ms exceeded.\nCall log:\n  - waiting for locator('#missing')"), "[-32003]"},
		{"other failure before the deadline", context.Background(), errors.New("target crashed"), "[-32005]"},
		// Playwright's own timeout can report before the call's deadline is
		// seen to pass; the call log alone must then classify the failure.
		{"disabled element before the deadline", context.Background(),
			errors.New("playwright: timeout: Timeout 500ms exceeded.\nCall log:\n  - waiting for locator('#off')\n    - locator resolved to <button disabled>Off</button>\n" +
				"  - attempting click action\n    - waiting for element to be visible, enabled and stable\n    - element is not enabled\n  - retrying click action"), "[-32002]"},
		{"slow type before the deadline", context.Background(),
			errors.New("playwright: timeout: Timeout 500ms exceeded.\nCall log:\n  - waiting for locator('#q')\n    - locator resolved to <input id=\"q\"/>\n" +
				"  - elementHandle.type(\"the element is not saved\")"), "[-32003]"},
		{"missing element before the deadline", context.Background(),
			errors.New("playwright: timeout: Timeout 500ms exceeded.\nCall log:\n  - waiting for locator('#missing')"), "[-32003]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := elementActionError(tc.ctx, tc.err, "click", "sess-123", "#off", &mockLocator{})
			if text := extractTextContent(result.Content); !result.IsError || !strings.HasPrefix(text, tc.want) {
				t.Errorf("elementActionError = %q, want an error starting with %s", text, tc.want)
			}
		})
	}
}

// callLog builds a Playwright timeout error whose call log has the given
// entries, written as Playwright writes them.
func callLog(entries ...string) error {
	return errors.New("playwright: timeout: Timeout 500ms exceeded.\nCall log:\n" + strings.Join(entries, "\n"))
}

// TestNeverActionable checks neverActionable against the call log of each
// element action, as Playwright 1.62 writes it.
func TestNeverActionable(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"click on a disabled button", callLog(
			"  - waiting for locator('#off')", "    - locator resolved to <button id=\"off\" disabled>Off</button>",
			"  - attempting click action", "    2 × waiting for element to be visible, enabled and stable",
			"      - element is not enabled", "    - retrying click action", "    - waiting 20ms",
			"    - waiting for element to be visible, enabled and stable", "    - element is not enabled",
			"  - retrying click action", "    - waiting 500ms"), true},
		{"click on a covered button", callLog(
			"  - waiting for locator('#covered')", "    - locator resolved to <button id=\"covered\">Covered</button>",
			"  - attempting click action", "    - waiting for element to be visible, enabled and stable",
			"    - element is visible, enabled and stable", "    - scrolling into view if needed", "    - done scrolling",
			"    - <div></div> intercepts pointer events", "  - retrying click action", "    - waiting 500ms"), true},
		{"click on a covered button with the last retry cut short", callLog(
			"  - attempting click action", "    - <div></div> intercepts pointer events", "  - retrying click action",
			"    - waiting 500ms", "    - waiting for element to be visible, enabled and stable",
			"    - element is visible, enabled and stable", "    - scrolling into view if needed"), true},
		{"click outside of the viewport", callLog(
			"  - attempting click action", "    - element is visible, enabled and stable", "    - scrolling into view if needed",
			"    - done scrolling", "    - element is outside of the viewport", "  - retrying click action"), true},
		{"hover on a hidden element", callLog(
			"  - waiting for locator('#hidden')", "    - locator resolved to <button id=\"hidden\">Hidden</button>",
			"  - attempting hover action", "    2 × waiting for element to be visible and stable",
			"      - element is not visible", "    - retrying hover action", "    - waiting 100ms"), true},
		{"fill on a disabled input", callLog(
			"  - waiting for locator('#locked')", "    - locator resolved to <input disabled id=\"locked\"/>",
			"    - fill(\"x\")", "  - attempting fill action", "    2 × waiting for element to be visible, enabled and editable",
			"      - element is not enabled", "  - retrying fill action", "    - waiting 500ms"), true},
		{"fill on a read-only input", callLog(
			"  - attempting fill action", "    - waiting for element to be visible, enabled and editable",
			"    - element is not editable", "  - retrying fill action"), true},
		{"select_option on a disabled select", callLog(
			"  - attempting select option action", "    - waiting for element to be visible and enabled",
			"    - element is not enabled", "  - retrying select option action"), true},
		{"select_option on a select enabled since, lacking the option", callLog(
			"  - attempting select option action", "    - waiting for element to be visible and enabled",
			"    - element is not enabled", "  - retrying select option action", "    - waiting 100ms",
			"    - waiting for element to be visible and enabled", "    - did not find some options",
			"  - retrying select option action"), false},
		{"a repeated not-actionable entry", callLog(
			"  - attempting click action", "    2 × element is not stable", "  - retrying click action"), true},
		{"a not-actionable entry, then the action performed", callLog(
			"  - attempting click action", "    - element is not stable", "  - retrying click action",
			"    - element is visible, enabled and stable", "    - scrolling into view if needed", "    - done scrolling",
			"    - performing click action"), false},
		{"the action performed, then a not-actionable entry", callLog(
			"  - attempting click action", "    - performing click action", "  - retrying click action",
			"    - element is not stable"), true},
		{"press on an element, which checks no state", callLog(
			"  - waiting for locator('#q')", "    - locator resolved to <input id=\"q\"/>", "  - elementHandle.press(\"Enter\")"), false},
		{"typed text naming a state", callLog(
			"  - waiting for locator('#q')", "    - locator resolved to <input id=\"q\"/>",
			"  - elementHandle.type(\"the element is not saved\")"), false},
		{"a selector and element preview naming a state", callLog(
			"  - waiting for locator('text=element is not enabled')",
			"    - locator resolved to <p>the element is outside of the viewport</p>"), false},
		{"a missing element", callLog("  - waiting for locator('#missing')"), false},
		{"no call log", errors.New("element is not enabled"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := neverActionable(tc.err); got != tc.want {
				t.Errorf("neverActionable = %v, want %v for %q", got, tc.want, tc.err)
			}
		})
	}
}

// TestHandleInteractionErrorMultipleMatch checks a strict mode violation becomes
// the multi-match error describing the first matches.
func TestHandleInteractionErrorMultipleMatch(t *testing.T) {
	strictErr := errors.New("playwright: Error: strict mode violation: locator('button') resolved to 4 elements:\n    1) <button>A</button>")
	loc := &mockLocator{evaluateAllFunc: func(_ string, arg ...any) (any, error) {
		if len(arg) != 1 || arg[0] != maxDescribedMatches {
			t.Errorf("EvaluateAll arg = %v, want %d", arg, maxDescribedMatches)
		}
		return []any{
			map[string]any{"tag": "button", "text": "Alpha"},
			map[string]any{"tag": "button", "text": strings.Repeat("b", 100)},
			map[string]any{"tag": "a", "text": ""},
		}, nil
	}}

	result := handleInteractionError(strictErr, "click", "button", loc)
	blocks := textBlocks(t, result)
	if len(blocks) != 2 {
		t.Fatalf("got %d blocks, want the error line and the matches: %q", len(blocks), blocks)
	}
	if want := "[-32002] Selector matched 4 elements (selector: button) (reason: the first 3 are described as JSON in the next content block). " + mcperrors.MultipleMatchSuggestion(); blocks[0] != want {
		t.Errorf("error line = %q, want %q", blocks[0], want)
	}
	var matches []map[string]string
	if err := json.Unmarshal([]byte(blocks[1]), &matches); err != nil {
		t.Fatalf("second block %q: %v", blocks[1], err)
	}
	want := []map[string]string{
		{"tag": "button", "text": "Alpha"},
		{"tag": "button", "text": strings.Repeat("b", 79) + "…"},
		{"tag": "a", "text": ""},
	}
	if fmt.Sprint(matches) != fmt.Sprint(want) {
		t.Errorf("matches = %v, want %v; only the first %d, cut to %d characters", matches, want, maxDescribedMatches, maxMatchTextChars)
	}

	t.Run("count from the locator when the message has none", func(t *testing.T) {
		loc := &mockLocator{countFunc: func() (int, error) { return 3, nil }}
		text := extractTextContent(handleInteractionError(errors.New("strict mode violation"), "hover", ".x", loc).Content)
		if !strings.HasPrefix(text, "[-32002] Selector matched 3 elements (selector: .x)") {
			t.Errorf("error = %q", text)
		}
		if !strings.Contains(text, "strict mode violation") {
			t.Errorf("without descriptions the cause should stay: %q", text)
		}
		if strings.Contains(text, "next content block") {
			t.Errorf("without descriptions the line should not point at a second block: %q", text)
		}
	})

	t.Run("Go caps the matches and cuts the tag the page returns", func(t *testing.T) {
		// The script runs in the page's world, where a replaced slice or
		// toLowerCase can return any number of items and a tag of any length.
		loc := &mockLocator{evaluateAllFunc: func(string, ...any) (any, error) {
			items := make([]any, 10)
			for i := range items {
				items[i] = map[string]any{"tag": strings.Repeat("t", 500), "text": "x"}
			}
			return items, nil
		}}
		blocks := textBlocks(t, handleInteractionError(strictErr, "click", "button", loc))
		if len(blocks) != 2 {
			t.Fatalf("got %d blocks, want 2: %q", len(blocks), blocks)
		}
		var matches []mcperrors.Match
		if err := json.Unmarshal([]byte(blocks[1]), &matches); err != nil {
			t.Fatalf("second block %q: %v", blocks[1], err)
		}
		if len(matches) != maxDescribedMatches {
			t.Fatalf("got %d matches, want %d", len(matches), maxDescribedMatches)
		}
		if want := strings.Repeat("t", maxMatchTextChars-1) + "…"; matches[0].Tag != want {
			t.Errorf("tag = %q, want it cut to %d characters", matches[0].Tag, maxMatchTextChars)
		}
	})
}

// TestWaitForHandler tests wait_for's validation, the locator it waits on, and
// its success and timeout results.
func TestWaitForHandler(t *testing.T) {
	// newPage returns a page whose locators all wait with waitFor and count
	// with count, and records how the locator was built: its source, then
	// " visible" when it keeps only visible matches.
	newPage := func(waitFor func(playwright.LocatorWaitForOptions) error, count func() (int, error), built *string) *mockInteractionPage {
		loc := &mockLocator{
			waitForFunc: waitFor,
			countFunc:   count,
			filterFunc: func(opts playwright.LocatorFilterOptions) {
				if opts.Visible != nil && *opts.Visible {
					*built += " visible"
				}
			},
		}
		return &mockInteractionPage{
			locatorFunc: func(selector string, _ ...playwright.PageLocatorOptions) playwright.Locator {
				*built = "locator:" + selector
				return loc
			},
			getByText: func(text any, opts ...playwright.PageGetByTextOptions) playwright.Locator {
				*built = fmt.Sprintf("text:%v", text)
				if len(opts) > 0 && opts[0].Exact != nil {
					*built += " exact"
				}
				return loc
			},
		}
	}
	ok := func(playwright.LocatorWaitForOptions) error { return nil }
	// wantState returns a waitFor that fails unless it is given state.
	wantState := func(state *playwright.WaitForSelectorState) func(playwright.LocatorWaitForOptions) error {
		return func(opts playwright.LocatorWaitForOptions) error {
			if opts.State == nil || *opts.State != *state {
				return fmt.Errorf("state = %v, want %v", opts.State, *state)
			}
			return nil
		}
	}

	tests := []struct {
		name      string
		args      map[string]any
		waitFor   func(playwright.LocatorWaitForOptions) error
		count     int  // the ref's match count; 1 when zero and noCount is false
		noCount   bool // the ref must not be resolved before the wait
		wantError bool
		want      []string
		wantBuilt string
	}{
		{name: "selector and text", args: map[string]any{"selector": "#a", "text": "Revenue"},
			wantError: true, want: []string{"[-32602]", "selector, ref, text"}},
		{name: "ref and text", args: map[string]any{"ref": "e3", "text": "Revenue"},
			wantError: true, want: []string{"[-32602]", "selector, ref, text"}},
		{name: "selector and ref", args: map[string]any{"selector": "#a", "ref": "e3"},
			wantError: true, want: []string{"[-32602]", "selector, ref, text"}},
		{name: "no condition", args: map[string]any{},
			wantError: true, want: []string{"[-32602]", "selector, ref, text"}},
		{name: "unknown state", args: map[string]any{"text": "Revenue", "state": "gone"},
			wantError: true, want: []string{"[-32602]", "state"}},
		{name: "malformed ref", args: map[string]any{"ref": "css=div"},
			wantError: true, want: []string{"[-32602]", "ref"}},
		{name: "text waits on any visible match, not exact", args: map[string]any{"text": "Revenue"},
			waitFor: wantState(playwright.WaitForSelectorStateVisible),
			want:    []string{"Condition met after", `text "Revenue" is visible`, "URL: https://example.com/"}, wantBuilt: "text:Revenue visible"},
		{name: "selector with hidden state waits until no match is visible", args: map[string]any{"selector": "#spinner", "state": "hidden"},
			waitFor: wantState(playwright.WaitForSelectorStateHidden),
			want:    []string{"#spinner is hidden"}, wantBuilt: "locator:#spinner visible"},
		{name: "selector with attached state", args: map[string]any{"selector": "#row", "state": "attached"},
			waitFor: wantState(playwright.WaitForSelectorStateAttached),
			want:    []string{"#row is attached"}, wantBuilt: "locator:#row"},
		{name: "selector with detached state", args: map[string]any{"selector": "#row", "state": "detached"},
			waitFor: wantState(playwright.WaitForSelectorStateDetached),
			want:    []string{"#row is detached"}, wantBuilt: "locator:#row"},
		{name: "ref", args: map[string]any{"ref": "e3"}, waitFor: ok,
			want: []string{"ref=e3 is visible"}, wantBuilt: "locator:aria-ref=e3 visible"},
		{name: "ref with attached state", args: map[string]any{"ref": "e3", "state": "attached"},
			waitFor: wantState(playwright.WaitForSelectorStateAttached),
			want:    []string{"ref=e3 is attached"}, wantBuilt: "locator:aria-ref=e3"},
		{name: "stale ref waiting to appear fails at once", args: map[string]any{"ref": "e3"}, waitFor: ok, count: -1,
			wantError: true, want: []string{"[-32002]", "e3"}, wantBuilt: "locator:aria-ref=e3"},
		{name: "ref with hidden state is not resolved first", args: map[string]any{"ref": "e3", "state": "hidden"}, noCount: true,
			waitFor: wantState(playwright.WaitForSelectorStateHidden),
			want:    []string{"ref=e3 is hidden"}, wantBuilt: "locator:aria-ref=e3 visible"},
		{name: "ref with detached state is not resolved first", args: map[string]any{"ref": "e3", "state": "detached"}, noCount: true,
			waitFor: wantState(playwright.WaitForSelectorStateDetached),
			want:    []string{"ref=e3 is detached"}, wantBuilt: "locator:aria-ref=e3"},
		{name: "timeout names the condition", args: map[string]any{"text": "Never", "timeout": float64(500)},
			waitFor: func(playwright.LocatorWaitForOptions) error {
				return fmt.Errorf("%w: Timeout 500ms exceeded", playwright.ErrTimeout)
			},
			wantError: true, want: []string{"[-32003]", `waiting for text "Never" to be visible`}, wantBuilt: "text:Never visible"},
		{name: "other failure", args: map[string]any{"selector": "#a"},
			waitFor: func(playwright.LocatorWaitForOptions) error {
				return errors.New("Target page, context or browser has been closed")
			},
			wantError: true, want: []string{"[-32005]"}, wantBuilt: "locator:#a visible"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var built string
			count := func() (int, error) {
				switch {
				case tt.noCount:
					t.Error("the ref was resolved before a wait for it to disappear")
					return 1, nil
				case tt.count < 0:
					return 0, nil
				case tt.count == 0:
					return 1, nil
				}
				return tt.count, nil
			}
			page := newPage(tt.waitFor, count, &built)
			mgr := &mockSessionManager{getSessionFunc: func(string) (*session.BrowserSession, bool) {
				return createInteractionSessionWithMockPage(page), true
			}}
			args := map[string]any{"sessionId": "sess-123"}
			for k, v := range tt.args {
				args[k] = v
			}
			result, err := WaitForHandler(mgr, DefaultTimeoutConfig())(context.Background(), mcp.CallToolRequest{
				Params: mcp.CallToolParams{Name: "wait_for", Arguments: args},
			})
			if err != nil {
				t.Fatalf("Unexpected error: %v", err)
			}
			text := extractTextContent(result.Content)
			if result.IsError != tt.wantError {
				t.Fatalf("IsError = %v, want %v: %s", result.IsError, tt.wantError, text)
			}
			for _, w := range tt.want {
				if !strings.Contains(text, w) {
					t.Errorf("result %q does not contain %q", text, w)
				}
			}
			if built != tt.wantBuilt {
				t.Errorf("locator built as %q, want %q", built, tt.wantBuilt)
			}
		})
	}

	// The timeout error reports the timeout Playwright was given, which an
	// earlier deadline on the incoming context makes shorter than the argument.
	t.Run("timeout reports the timeout Playwright used", func(t *testing.T) {
		var given float64
		var built string
		page := newPage(func(opts playwright.LocatorWaitForOptions) error {
			given = *opts.Timeout
			return fmt.Errorf("%w: Timeout exceeded", playwright.ErrTimeout)
		}, nil, &built)
		mgr := &mockSessionManager{getSessionFunc: func(string) (*session.BrowserSession, bool) {
			return createInteractionSessionWithMockPage(page), true
		}}
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		result, err := WaitForHandler(mgr, DefaultTimeoutConfig())(ctx, mcp.CallToolRequest{
			Params: mcp.CallToolParams{Name: "wait_for", Arguments: map[string]any{"sessionId": "sess-123", "text": "Never", "timeout": float64(5000)}},
		})
		if err != nil {
			t.Fatalf("Unexpected error: %v", err)
		}
		text := extractTextContent(result.Content)
		if given <= 0 || given > 300 {
			t.Fatalf("Playwright timeout = %v, want at most the context's 300ms", given)
		}
		if want := fmt.Sprintf("%dms", int(given)); !strings.Contains(text, want) || strings.Contains(text, "5000ms") {
			t.Errorf("timeout error %q, want it to report %s", text, want)
		}
	})
}

// TestScrollToolDescription checks that the scroll description gives the
// two-calls stop rule, not a stop at the first heightGrew false, and that a
// target scroll measures the document.
func TestScrollToolDescription(t *testing.T) {
	desc := ScrollTool().Description
	for _, want := range []string{
		"repeat to: bottom until two calls in a row return the same scrollHeight and container",
		"heightGrew false alone does not mean the feed has ended",
		"a selector or ref scroll always measures the document",
	} {
		if !strings.Contains(desc, want) {
			t.Errorf("scroll description %q does not contain %q", desc, want)
		}
	}
	if strings.Contains(desc, "until heightGrew is false") {
		t.Errorf("scroll description %q still says to stop when heightGrew is false", desc)
	}
}

// TestScrollHandler tests scroll's validation, the scroll it performs, the
// position it reports, and its failures.
func TestScrollHandler(t *testing.T) {
	tests := []struct {
		name           string
		args           map[string]any
		container      string // the container the page script reports
		failScript     string // a page script that fails
		scrollIntoView error  // what ScrollIntoViewIfNeeded returns
		matches        int    // how many elements a selector matches, 1 when zero
		noMatch        bool   // the selector matches nothing
		wantError      bool
		want           []string
		wantScroll     string // the to argument of the page scroll, or "into view"
		wantShortWait  bool   // the growth wait is cut below scrollGrowthWait
	}{
		{name: "target and to", args: map[string]any{"selector": "#a", "to": "bottom"},
			wantError: true, want: []string{"[-32602]", "to"}},
		{name: "unknown direction", args: map[string]any{"to": "sideways"},
			wantError: true, want: []string{"[-32602]", "to"}},
		{name: "selector and ref", args: map[string]any{"selector": "#a", "ref": "e3"},
			wantError: true, want: []string{"[-32602]", "selector, ref"}},
		{name: "default scrolls down", args: map[string]any{},
			want: []string{`"scrollY":600`, `"heightGrew":true`}, wantScroll: "down"},
		{name: "to up", args: map[string]any{"to": "up"}, want: []string{`"scrollY":600`}, wantScroll: "up"},
		{name: "to top", args: map[string]any{"to": "top"}, want: []string{`"scrollY":600`}, wantScroll: "top"},
		{name: "to bottom", args: map[string]any{"to": "bottom"},
			want: []string{`"atBottom":false`}, wantScroll: "bottom"},
		{name: "inner container", args: map[string]any{"to": "bottom"}, container: "main#list",
			want: []string{`"container":"main#list"`, `"scrollY":600`}, wantScroll: "bottom"},
		{name: "selector scrolls into view", args: map[string]any{"selector": "#far"},
			want: []string{`"viewportHeight":600`}, wantScroll: "into view"},
		{name: "selector with several matches scrolls to the first", args: map[string]any{"selector": "footer"}, matches: 2,
			want: []string{`"viewportHeight":600`}, wantScroll: "into view"},
		{name: "selector matches nothing", args: map[string]any{"selector": "#missing"}, noMatch: true,
			wantError: true, want: []string{"[-32002]", "#missing"}},
		{name: "short deadline cuts the growth wait", args: map[string]any{"timeout": float64(300)},
			want: []string{`"scrollY":600`}, wantScroll: "down", wantShortWait: true},
		{name: "height read fails", args: map[string]any{"selector": "#far"}, failScript: scrollHeightScript,
			wantError: true, want: []string{"[-32005]", "#far"}},
		{name: "page scroll fails", args: map[string]any{"to": "bottom"}, failScript: scrollPageScript,
			wantError: true, want: []string{"[-32005]", "to=bottom"}},
		{name: "position read fails", args: map[string]any{"selector": "#far"}, failScript: scrollSettleScript,
			wantError: true, want: []string{"[-32005]", "#far"}, wantScroll: "into view"},
		{name: "scroll into view fails", args: map[string]any{"selector": "#far"},
			scrollIntoView: errors.New("Element is not attached to the DOM"),
			wantError:      true, want: []string{"[-32002]", "#far"}, wantScroll: "into view"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var scrolled string
			var wait int64 = -1
			position := map[string]any{"scrollY": 600, "scrollHeight": 3000, "viewportHeight": 600, "atBottom": false, "heightGrew": true}
			if tt.container != "" {
				position["container"] = tt.container
			}
			matches := tt.matches
			if matches == 0 && !tt.noMatch {
				matches = 1
			}
			// Only the first match scrolls into view; scrolling the whole
			// selector would show as "unnarrowed".
			first := &mockLocator{scrollIntoViewFunc: func(playwright.LocatorScrollIntoViewIfNeededOptions) error {
				scrolled = "into view"
				return tt.scrollIntoView
			}}
			loc := &mockLocator{
				countFunc: func() (int, error) { return matches, nil },
				firstFunc: func() playwright.Locator { return first },
				scrollIntoViewFunc: func(playwright.LocatorScrollIntoViewIfNeededOptions) error {
					scrolled = "unnarrowed"
					return nil
				},
			}
			page := &mockInteractionPage{
				locatorFunc: func(string, ...playwright.PageLocatorOptions) playwright.Locator {
					return loc
				},
				evaluateFunc: func(expression string, arg ...any) (any, error) {
					if expression == tt.failScript {
						return nil, errors.New("script failed")
					}
					switch expression {
					case scrollHeightScript:
						return 2400, nil
					case scrollPageScript:
						page := arg[0].(map[string]any)
						scrolled = page["to"].(string)
						wait = page["wait"].(int64)
						return position, nil
					case scrollSettleScript:
						settle := arg[0].(map[string]any)
						if before := settle["before"]; before != 2400 {
							return nil, fmt.Errorf("before = %v, want 2400", before)
						}
						wait = settle["wait"].(int64)
						return position, nil
					}
					return nil, fmt.Errorf("unexpected script %q", expression)
				},
			}
			mgr := &mockSessionManager{getSessionFunc: func(string) (*session.BrowserSession, bool) {
				return createInteractionSessionWithMockPage(page), true
			}}
			args := map[string]any{"sessionId": "sess-123"}
			for k, v := range tt.args {
				args[k] = v
			}
			result, err := ScrollHandler(mgr, DefaultTimeoutConfig())(context.Background(), mcp.CallToolRequest{
				Params: mcp.CallToolParams{Name: "scroll", Arguments: args},
			})
			if err != nil {
				t.Fatalf("Unexpected error: %v", err)
			}
			text := extractTextContent(result.Content)
			if result.IsError != tt.wantError {
				t.Fatalf("IsError = %v, want %v: %s", result.IsError, tt.wantError, text)
			}
			for _, w := range tt.want {
				if !strings.Contains(text, w) {
					t.Errorf("result %q does not contain %q", text, w)
				}
			}
			if scrolled != tt.wantScroll {
				t.Errorf("scrolled %q, want %q", scrolled, tt.wantScroll)
			}
			if tt.wantError {
				return
			}
			var got scrollResult
			if err := json.Unmarshal([]byte(text), &got); err != nil {
				t.Errorf("result is not scroll JSON: %v", err)
			}
			if tt.container == "" && strings.Contains(text, "container") {
				t.Errorf("result %q has a container key for a document scroll", text)
			}
			full := scrollGrowthWait.Milliseconds()
			if tt.wantShortWait && (wait < 0 || wait >= full) {
				t.Errorf("growth wait = %dms under a 300ms timeout, want under %dms", wait, full)
			}
			if !tt.wantShortWait && wait != full {
				t.Errorf("growth wait = %dms, want %dms", wait, full)
			}
		})
	}
}
