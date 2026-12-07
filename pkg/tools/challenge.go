package tools

import (
	"context"
	"log/slog"
	"net/url"
	"strings"

	"github.com/mxschmitt/playwright-go"
)

// The vendors a challenge names: words from this fixed list, never text the
// page supplies.
const (
	vendorCloudflare = "cloudflare"
	vendorRecaptcha  = "recaptcha"
	vendorHcaptcha   = "hcaptcha"
	vendorDatadome   = "datadome"
	vendorPerimeterX = "perimeterx"
	vendorUnknown    = "unknown"
)

// The kinds of challenge, a best guess at what it waits for.
const (
	// kindManaged looks like it clears on its own, as Cloudflare's interstitial
	// does. Such a page can escalate to a checkbox without loading a new
	// document, so it is never a promise.
	kindManaged = "managed"
	// kindInteractive looks like it waits for input.
	kindInteractive = "interactive"
	// kindBlock is a refusal with nothing to pass.
	kindBlock = "block"
	// kindUnknown is a challenge the signals do not place.
	kindUnknown = "unknown"
)

// challenge classifies a suspected block: the server's reading of signals the
// page controls (its title, markers, response header, embedded frames, and
// layout). It is data, not instructions.
type challenge struct {
	// Vendor is who looks to be challenging, one of the vendor constants.
	Vendor string `json:"vendor"`
	// Kind is one of the kind constants.
	Kind string `json:"kind"`
	// Widget is where the page placed the challenge widget's frame, omitted
	// when none was found or its box could not be read.
	Widget *challengeWidget `json:"widget,omitempty"`
}

// challengeWidget is the bounding box of a challenge widget's frame element,
// in viewport CSS pixels.
type challengeWidget struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

// challengeClass is the vendor and kind a suspected-block marker gives.
type challengeClass struct {
	vendor string
	kind   string
}

// markerChallenges gives the vendor and kind of the suspected block each
// marker in suspectedBlockMarkers reports. Every marker has a row; a marker
// added without one fails TestChallengeClassification. The header marker sets
// only the vendor, since Cloudflare sends the header on interactive challenges
// too; classifyChallenge never reads its kind.
var markerChallenges = map[blockMarker]challengeClass{
	{markerHeader, cfMitigatedChallenge}:                          {vendorCloudflare, kindUnknown},
	{markerTitle, "Just a moment..."}:                             {vendorCloudflare, kindManaged},
	{markerTitlePrefix, "Attention Required!"}:                    {vendorCloudflare, kindBlock},
	{markerSelector, "#challenge-form"}:                           {vendorCloudflare, kindManaged},
	{markerSelector, "#cf-challenge-running"}:                     {vendorCloudflare, kindManaged},
	{markerSelector, "#px-captcha"}:                               {vendorPerimeterX, kindInteractive},
	{markerShortPageSelector, `iframe[src*="captcha"]`}:           {vendorUnknown, kindBlock},
	{markerShortPageTitle, "Access Denied"}:                       {vendorUnknown, kindBlock},
	{markerShortPageTitle, "Client Challenge"}:                    {vendorUnknown, kindBlock},
	{markerShortPageTitle, "Are you not a robot?"}:                {vendorUnknown, kindBlock},
	{markerShortPageTitle, "Access to this page has been denied"}: {vendorUnknown, kindBlock},
	{markerShortPageTitle, "Robot or human?"}:                     {vendorUnknown, kindBlock},
	{markerShortPageTitleContains, "Undeclared Automated Tool"}:   {vendorUnknown, kindBlock},
	{markerShortPagePath, "/showcaptcha"}:                         {vendorUnknown, kindBlock},
	{markerShortPagePath, "/sorry/"}:                              {vendorUnknown, kindBlock},
	{markerStatus, "202"}:                                         {vendorUnknown, kindBlock},
}

// widgetVendor returns the vendor whose challenge widget a frame at rawURL
// serves, or "" when the URL is not a known widget's: host
// challenges.cloudflare.com is Cloudflare's; a /recaptcha/ path on
// www.google.com or www.recaptcha.net is reCAPTCHA's; hcaptcha.com and its
// subdomains are hCaptcha's; captcha-delivery.com and its subdomains are
// DataDome's.
func widgetVendor(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	switch {
	case host == "challenges.cloudflare.com":
		return vendorCloudflare
	case (host == "www.google.com" || host == "www.recaptcha.net") && strings.HasPrefix(u.Path, "/recaptcha/"):
		return vendorRecaptcha
	case host == "hcaptcha.com" || strings.HasSuffix(host, ".hcaptcha.com"):
		return vendorHcaptcha
	case host == "captcha-delivery.com" || strings.HasSuffix(host, ".captcha-delivery.com"):
		return vendorDatadome
	}
	return ""
}

// classifyChallenge returns the challenge a suspected block is, from its
// signals in order: challenged, the shown document's cf-mitigated: challenge
// header, sets the vendor to Cloudflare and never the kind; widget, the vendor
// of a widget frame on the page or "", sets both, a Cloudflare widget being
// managed on a Cloudflare challenge page and interactive elsewhere, and every
// other widget interactive; marker, the first marker other than the header
// that matched, or nil, gives both through markerChallenges. With none of
// them, both are unknown.
func classifyChallenge(challenged bool, marker *blockMarker, widget string) *challenge {
	c := &challenge{Vendor: vendorUnknown, Kind: kindUnknown}
	cloudflarePage := challenged
	if marker != nil {
		if class, ok := markerChallenges[*marker]; ok {
			c.Vendor, c.Kind = class.vendor, class.kind
			cloudflarePage = cloudflarePage || class.vendor == vendorCloudflare
		}
	}
	switch widget {
	case "":
	case vendorCloudflare:
		c.Vendor, c.Kind = vendorCloudflare, kindInteractive
		if cloudflarePage {
			c.Kind = kindManaged
		}
	default:
		c.Vendor, c.Kind = widget, kindInteractive
	}
	if challenged {
		c.Vendor = vendorCloudflare
	}
	return c
}

// findChallengeWidget looks, within ctx, for a challenge widget's frame among
// page's frames, by frame URL, and returns the first one's vendor and the box
// of its frame element. It returns "" when no frame is a widget's, and a nil
// box when the box could not be read, as when the frame element is not
// rendered, the read fails, or ctx ends first; a failure only leaves the box
// out.
func findChallengeWidget(ctx context.Context, page playwright.Page) (string, *challengeWidget) {
	type found struct {
		frame  playwright.Frame
		vendor string
	}
	v, err := callWithContext(ctx, func() (any, error) {
		for _, frame := range page.Frames() {
			if frame.ParentFrame() == nil {
				continue
			}
			if vendor := widgetVendor(frame.URL()); vendor != "" {
				return found{frame, vendor}, nil
			}
		}
		return found{}, nil
	})
	if err != nil {
		slog.Debug("challenge widget scan failed or was abandoned", "error", err)
		return "", nil
	}
	widget, _ := v.(found)
	if widget.vendor == "" {
		return "", nil
	}
	box, err := callWithContext(ctx, func() (any, error) {
		element, err := widget.frame.FrameElement()
		if err != nil {
			return nil, err
		}
		defer func() { _ = element.Dispose() }()
		return element.BoundingBox()
	})
	if err != nil {
		slog.Debug("challenge widget box could not be read", "vendor", widget.vendor, "error", err)
		return widget.vendor, nil
	}
	rect, _ := box.(*playwright.Rect)
	if rect == nil {
		return widget.vendor, nil
	}
	return widget.vendor, &challengeWidget{X: rect.X, Y: rect.Y, Width: rect.Width, Height: rect.Height}
}
