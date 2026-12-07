package tools

import (
	"strings"
	"testing"
)

// blockResult is what detectSuspectedBlockJS returns when the marker whose
// value reason names matched, or when none did for an empty reason. A reason
// naming no marker gets no marker index, so it classifies as unknown.
func blockResult(reason string) map[string]any {
	if reason != "" {
		for i, m := range suspectedBlockMarkers {
			if strings.Contains(reason, m.value) {
				return map[string]any{"reason": reason, "index": i, "classIndex": i}
			}
		}
	}
	return map[string]any{"reason": reason, "index": -1, "classIndex": -1}
}

// TestChallengeClassification checks the vendor and kind each suspected-block
// marker gives, that every marker has a row in markerChallenges, and how the
// header, a widget frame, and the marker combine.
func TestChallengeClassification(t *testing.T) {
	// want is the table issue #258 sets: the Cloudflare markers, the
	// PerimeterX selector, and every other marker unknown and block. The
	// header marker sets only the vendor.
	want := map[string]challengeClass{
		"header cf-mitigated: challenge":                     {vendorCloudflare, kindUnknown},
		"title Just a moment...":                             {vendorCloudflare, kindManaged},
		"selector #challenge-form":                           {vendorCloudflare, kindManaged},
		"selector #cf-challenge-running":                     {vendorCloudflare, kindManaged},
		"titlePrefix Attention Required!":                    {vendorCloudflare, kindBlock},
		"selector #px-captcha":                               {vendorPerimeterX, kindInteractive},
		`shortPageSelector iframe[src*="captcha"]`:           {vendorUnknown, kindBlock},
		"shortPageTitle Access Denied":                       {vendorUnknown, kindBlock},
		"shortPageTitle Client Challenge":                    {vendorUnknown, kindBlock},
		"shortPageTitle Are you not a robot?":                {vendorUnknown, kindBlock},
		"shortPageTitle Access to this page has been denied": {vendorUnknown, kindBlock},
		"shortPageTitle Robot or human?":                     {vendorUnknown, kindBlock},
		"shortPageTitleContains Undeclared Automated Tool":   {vendorUnknown, kindBlock},
		"shortPagePath /showcaptcha":                         {vendorUnknown, kindBlock},
		"shortPagePath /sorry/":                              {vendorUnknown, kindBlock},
		"status 202":                                         {vendorUnknown, kindBlock},
	}

	t.Run("every marker has a table row with the vendor and kind the issue gives", func(t *testing.T) {
		for _, m := range suspectedBlockMarkers {
			name := string(m.kind) + " " + m.value
			class, ok := markerChallenges[m]
			if !ok {
				t.Errorf("marker %q has no row in markerChallenges", name)
				continue
			}
			if w, ok := want[name]; !ok {
				t.Errorf("marker %q is not in this test's table; add the vendor and kind it should give", name)
			} else if class != w {
				t.Errorf("marker %q gives %+v, want %+v", name, class, w)
			}
		}
		if len(markerChallenges) != len(suspectedBlockMarkers) {
			t.Errorf("markerChallenges has %d rows for %d markers; remove rows for markers that are gone", len(markerChallenges), len(suspectedBlockMarkers))
		}
	})

	t.Run("a marker alone gives its row", func(t *testing.T) {
		for i := range suspectedBlockMarkers {
			m := suspectedBlockMarkers[i]
			if m.kind == markerHeader {
				continue
			}
			got := classifyChallenge(false, &m, "")
			if w := markerChallenges[m]; *got != (challenge{Vendor: w.vendor, Kind: w.kind}) {
				t.Errorf("marker %s %q classified %+v, want %+v", m.kind, m.value, *got, w)
			}
		}
	})

	justAMoment := blockMarker{markerTitle, "Just a moment..."}
	accessDenied := blockMarker{markerShortPageTitle, "Access Denied"}
	captchaFrame := blockMarker{markerShortPageSelector, `iframe[src*="captcha"]`}
	for _, tc := range []struct {
		name       string
		challenged bool
		marker     *blockMarker
		widget     string
		want       challenge
	}{
		{"nothing places it", false, nil, "", challenge{vendorUnknown, kindUnknown, nil}},
		{"header alone sets the vendor only", true, nil, "", challenge{vendorCloudflare, kindUnknown, nil}},
		{"header with a managed marker", true, &justAMoment, "", challenge{vendorCloudflare, kindManaged, nil}},
		{"header with an unknown marker keeps its kind", true, &accessDenied, "", challenge{vendorCloudflare, kindBlock, nil}},
		{"reCAPTCHA widget is interactive", false, &captchaFrame, vendorRecaptcha, challenge{vendorRecaptcha, kindInteractive, nil}},
		{"hCaptcha widget is interactive", false, &accessDenied, vendorHcaptcha, challenge{vendorHcaptcha, kindInteractive, nil}},
		{"DataDome widget is interactive", false, nil, vendorDatadome, challenge{vendorDatadome, kindInteractive, nil}},
		{"widget outranks a managed marker", false, &justAMoment, vendorRecaptcha, challenge{vendorRecaptcha, kindInteractive, nil}},
		{"Cloudflare widget on a Cloudflare page is managed", false, &justAMoment, vendorCloudflare, challenge{vendorCloudflare, kindManaged, nil}},
		{"Cloudflare widget on a challenged page is managed", true, nil, vendorCloudflare, challenge{vendorCloudflare, kindManaged, nil}},
		{"Cloudflare widget elsewhere is interactive", false, &accessDenied, vendorCloudflare, challenge{vendorCloudflare, kindInteractive, nil}},
		{"header outranks a widget's vendor", true, nil, vendorRecaptcha, challenge{vendorCloudflare, kindInteractive, nil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyChallenge(tc.challenged, tc.marker, tc.widget); *got != tc.want {
				t.Errorf("classifyChallenge = %+v, want %+v", *got, tc.want)
			}
		})
	}
}

func TestWidgetVendor(t *testing.T) {
	for _, tc := range []struct {
		url  string
		want string
	}{
		{"https://challenges.cloudflare.com/cdn-cgi/challenge-platform/h/b/turnstile/if/ov2/av0/rcv0/0/abc", vendorCloudflare},
		{"https://CHALLENGES.cloudflare.com/x", vendorCloudflare},
		{"https://www.google.com/recaptcha/api2/anchor?k=key", vendorRecaptcha},
		{"https://www.recaptcha.net/recaptcha/enterprise/anchor", vendorRecaptcha},
		{"https://www.google.com/search?q=recaptcha", ""},
		{"https://google.com/recaptcha/api2/anchor", ""},
		{"https://hcaptcha.com/captcha", vendorHcaptcha},
		{"https://newassets.hcaptcha.com/captcha/v1/abc/static/hcaptcha.html", vendorHcaptcha},
		{"https://nothcaptcha.com/", ""},
		{"https://geo.captcha-delivery.com/captcha/?initialCid=x", vendorDatadome},
		{"https://captcha-delivery.com/", vendorDatadome},
		{"https://example.com/captcha-delivery.com", ""},
		{"https://cloudflare.com/", ""},
		{"about:blank", ""},
		{"data:text/html,<p>challenges.cloudflare.com</p>", ""},
		{"", ""},
		{"://bad", ""},
	} {
		if got := widgetVendor(tc.url); got != tc.want {
			t.Errorf("widgetVendor(%q) = %q, want %q", tc.url, got, tc.want)
		}
	}
}
