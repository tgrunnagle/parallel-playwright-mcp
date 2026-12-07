package tools

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
)

// fakeWidgetPage is a page whose frames are the fakes it holds.
type fakeWidgetPage struct {
	playwright.Page
	frames []playwright.Frame
}

func (p *fakeWidgetPage) Frames() []playwright.Frame { return p.frames }

// fakeWidgetFrame is a frame at url, a child frame unless main is set, whose
// element is element or fails with elementErr.
type fakeWidgetFrame struct {
	playwright.Frame
	url        string
	main       bool
	element    *fakeWidgetElement
	elementErr error
}

func (f *fakeWidgetFrame) URL() string { return f.url }

func (f *fakeWidgetFrame) ParentFrame() playwright.Frame {
	if f.main {
		return nil
	}
	return &fakeWidgetFrame{main: true}
}

func (f *fakeWidgetFrame) FrameElement() (playwright.ElementHandle, error) {
	if f.elementErr != nil {
		return nil, f.elementErr
	}
	return f.element, nil
}

// fakeWidgetElement is a frame element whose box is box, or whose box read fails
// with boxErr.
type fakeWidgetElement struct {
	playwright.ElementHandle
	box      *playwright.Rect
	boxErr   error
	disposed bool
}

func (e *fakeWidgetElement) BoundingBox() (*playwright.Rect, error) { return e.box, e.boxErr }

func (e *fakeWidgetElement) Dispose() error {
	e.disposed = true
	return nil
}

func TestFindChallengeWidget(t *testing.T) {
	const anchor = "https://www.google.com/recaptcha/api2/anchor?k=key"
	box := &playwright.Rect{X: 30, Y: 40, Width: 304, Height: 78}

	t.Run("a widget frame gives its vendor and box", func(t *testing.T) {
		element := &fakeWidgetElement{box: box}
		page := &fakeWidgetPage{frames: []playwright.Frame{
			&fakeWidgetFrame{url: "https://example.com/", main: true},
			&fakeWidgetFrame{url: "https://example.com/ad"},
			&fakeWidgetFrame{url: anchor, element: element},
		}}
		vendor, widget := findChallengeWidget(context.Background(), page)
		if vendor != vendorRecaptcha || widget == nil || *widget != (challengeWidget{X: 30, Y: 40, Width: 304, Height: 78}) {
			t.Errorf("findChallengeWidget = %q, %+v; want recaptcha and the box", vendor, widget)
		}
		if !element.disposed {
			t.Error("the frame element was not disposed")
		}
	})

	t.Run("a widget URL on the main frame is not a widget", func(t *testing.T) {
		page := &fakeWidgetPage{frames: []playwright.Frame{&fakeWidgetFrame{url: anchor, main: true}}}
		if vendor, widget := findChallengeWidget(context.Background(), page); vendor != "" || widget != nil {
			t.Errorf("findChallengeWidget = %q, %+v; want nothing", vendor, widget)
		}
	})

	t.Run("a box that cannot be read keeps the vendor", func(t *testing.T) {
		for name, frame := range map[string]*fakeWidgetFrame{
			"frame element fails": {url: anchor, elementErr: errors.New("frame detached")},
			"box read fails":      {url: anchor, element: &fakeWidgetElement{boxErr: errors.New("element detached")}},
			"no box":              {url: anchor, element: &fakeWidgetElement{}},
		} {
			page := &fakeWidgetPage{frames: []playwright.Frame{frame}}
			if vendor, widget := findChallengeWidget(context.Background(), page); vendor != vendorRecaptcha || widget != nil {
				t.Errorf("%s: findChallengeWidget = %q, %+v; want recaptcha with no widget", name, vendor, widget)
			}
		}
	})

	t.Run("a box read the context outlasts is abandoned, keeping the vendor", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		release := make(chan struct{})
		defer close(release)
		frame := &blockingFrame{fakeWidgetFrame: fakeWidgetFrame{url: anchor}, release: release}
		page := &fakeWidgetPage{frames: []playwright.Frame{frame}}
		if vendor, widget := findChallengeWidget(ctx, page); vendor != vendorRecaptcha || widget != nil {
			t.Errorf("findChallengeWidget = %q, %+v; want recaptcha with no widget", vendor, widget)
		}
	})
}

// blockingFrame is a widget frame whose element read waits for release.
type blockingFrame struct {
	fakeWidgetFrame
	release chan struct{}
}

func (f *blockingFrame) FrameElement() (playwright.ElementHandle, error) {
	<-f.release
	return nil, errors.New("released")
}
