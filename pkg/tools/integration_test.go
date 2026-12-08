//go:build integration

package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"image/png"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
	pkgerrors "github.com/tgrunnagle/parallel-playwright-mcp/pkg/errors"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// startTestHTTPServer starts a local HTTP server that serves simple test pages.
// Each path (/page1, /page2, /page3, etc.) returns a distinct HTML page.
func startTestHTTPServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		page := r.URL.Path
		if page == "/" {
			page = "Home"
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, "<html><body><h1>%s</h1></body></html>", page)
	})
	mux.HandleFunc("/accessible", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<html><body><nav><a href="#">Home</a></nav><main><h1>Title</h1><button aria-label="Submit Form">Submit</button></main></body></html>`)
	})
	mux.HandleFunc("/a11y-semantic", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><body>
			<nav aria-label="Main Navigation"><a href="/home">Home</a><a href="/about">About</a></nav>
			<main>
				<h1>Page Title</h1>
				<h2>Section</h2>
				<article><p>Article content</p></article>
				<aside>Sidebar</aside>
			</main>
			<footer>Footer content</footer>
		</body></html>`)
	})
	mux.HandleFunc("/a11y-forms", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><body>
			<form>
				<label for="name">Name</label>
				<input id="name" type="text" />
				<label for="email">Email</label>
				<input id="email" type="email" />
				<input type="checkbox" id="agree" aria-label="I agree to terms" />
				<select id="role" aria-label="Select role">
					<option>Admin</option>
					<option>User</option>
				</select>
				<textarea id="bio" aria-label="Biography"></textarea>
				<button type="submit" aria-expanded="false">Submit</button>
			</form>
		</body></html>`)
	})
	mux.HandleFunc("/a11y-hidden", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><body>
			<div>
				<p>Visible text</p>
				<p style="display:none">Hidden text</p>
				<p style="visibility:hidden">Invisible text</p>
				<button>Visible Button</button>
				<button style="display:none">Hidden Button</button>
				<button style="visibility:hidden">Invisible Button</button>
				<div aria-hidden="true"><button>Decorative Button</button></div>
			</div>
		</body></html>`)
	})
	mux.HandleFunc("/a11y-password", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><body>
			<form>
				<label for="user">Username</label>
				<input id="user" type="text" />
				<label for="pass">Password</label>
				<input id="pass" type="password" />
				<label for="pass-placeholder">PIN</label>
				<input id="pass-placeholder" type="password" placeholder="Enter your PIN" />
				<input id="pass-quoted" type="password" aria-label="Passphrase: 8+ chars" />
				<input id="pass-covered" type="password" aria-label="Covered" style="pointer-events:none" />
				<input id="pass-tiny" type="password" aria-label="Tiny" style="width:0;height:0;padding:0;border:0" />
				<input id="pass-searchbox" type="password" role="searchbox" aria-label="Search key" />
				<input id="pass-combobox" type="password" role="combobox" aria-label="Combo key" />
				<input id="pass-regex" type="password" aria-label="/pw/" />
				<input id="pass-empty" type="password" aria-label="Password: 8+ chars" />
				<iframe srcdoc="<input id='pass-frame' type='password' role='searchbox' aria-label='Frame key' value='frame-secret'>"></iframe>
			</form>
		</body></html>`)
	})
	mux.HandleFunc("/a11y-headings", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><body>
			<h1>Level 1</h1>
			<h2>Level 2</h2>
			<h3>Level 3</h3>
			<h4>Level 4</h4>
		</body></html>`)
	})
	mux.HandleFunc("/a11y-lists", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><body>
			<ul>
				<li>Apple</li>
				<li>Banana</li>
			</ul>
			<ol>
				<li>First</li>
				<li>Second</li>
			</ol>
		</body></html>`)
	})
	mux.HandleFunc("/a11y-labelledby", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><body>
			<h2 id="section-title">Settings</h2>
			<section aria-labelledby="section-title" role="region">
				<p>Configuration options</p>
			</section>
		</body></html>`)
	})
	mux.HandleFunc("/md-headings", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><body>
			<h1>Main Title</h1>
			<h2>Subtitle</h2>
			<h3>Section</h3>
			<p>Body text</p>
		</body></html>`)
	})
	mux.HandleFunc("/md-links", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><body>
			<p>Visit <a href="https://example.com">Example Site</a> for more info.</p>
		</body></html>`)
	})
	mux.HandleFunc("/md-lists", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><body>
			<ul>
				<li>Apple</li>
				<li>Banana</li>
				<li>Cherry</li>
			</ul>
			<ol>
				<li>First</li>
				<li>Second</li>
				<li>Third</li>
			</ol>
		</body></html>`)
	})
	mux.HandleFunc("/md-formatting", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><body>
			<p>This is <strong>bold text</strong> and <em>italic text</em>.</p>
		</body></html>`)
	})
	mux.HandleFunc("/md-table", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><body>
			<table>
				<thead><tr><th>Name</th><th>Age</th></tr></thead>
				<tbody>
					<tr><td>Alice</td><td>30</td></tr>
					<tr><td>Bob</td><td>25</td></tr>
					<tr><td>Carol|Dee</td><td>40</td></tr>
				</tbody>
			</table>
		</body></html>`)
	})
	mux.HandleFunc("/md-financial-table", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><body>
			<table id="colspan">
				<tr><th colspan="2">Three Months Ended</th><th colspan="2">Nine Months Ended</th></tr>
				<tr><td>2024</td><td>2023</td><td>2024</td><td>2023</td></tr>
			</table>
			<table id="rowspan">
				<tr><th>Segment</th><th>Metric</th><th>Value</th></tr>
				<tr><td rowspan="2">Cloud</td><td>Revenue</td><td>100</td></tr>
				<tr><td>Margin</td><td>40</td></tr>
				<tr><td>Devices</td><td>Revenue</td><td>70</td></tr>
			</table>
			<table id="sec">
				<tr><td></td><td></td><td></td><td></td><td></td><td></td><td></td></tr>
				<tr><td>Item</td><td></td><td>2024</td><td></td><td></td><td>2023</td><td></td></tr>
				<tr><td>Revenue</td><td>$</td><td>1,234</td><td></td><td>$</td><td>(56</td><td>)</td></tr>
				<tr><td>Margin</td><td></td><td>12.5</td><td>%</td><td></td><td>11.0</td><td>%</td></tr>
			</table>
			<table id="edgar">
				<tr><td></td><td colspan="3">Three Months Ended</td><td colspan="3">Nine Months Ended</td></tr>
				<tr><td>Net sales</td><td>$</td><td>94,930</td><td>&nbsp;</td><td>$</td><td>296,105</td><td>&nbsp;</td></tr>
				<tr><td>Net loss</td><td></td><td>(1,200</td><td>)</td><td></td><td>(3,400</td><td>)</td></tr>
			</table>
			<table id="secret">
				<tr><th>Field</th><th></th><th>Value</th></tr>
				<tr><td>Password</td><td></td><td><input type="password" aria-label="Table password" value="table-secret"></td></tr>
				<tr><td>Fee</td><td>$</td><td>5</td></tr>
			</table>
		</body></html>`)
	})
	mux.HandleFunc("/md-aria-table", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><head><style>[role=row] { display: flex; }</style></head><body>
			<div role="grid" id="grouped">
				<div role="rowgroup">
					<div role="row"><div role="columnheader">Item</div><div role="columnheader">2024</div><div role="columnheader">2023</div></div>
				</div>
				<div role="rowgroup">
					<div role="row"><div role="rowheader">Revenue</div><div role="gridcell">1,000</div><div role="gridcell">900</div></div>
					<div role="row" style="display:none"><div role="rowheader">Hidden row</div><div role="gridcell">1</div><div role="gridcell">2</div></div>
					<div role="row"><div role="rowheader">Net income</div><div role="gridcell"><span>200</span></div><div role="gridcell" style="display:none">hidden cell</div><div role="gridcell">180</div></div>
				</div>
			</div>
			<div role="table" id="flat">
				<div role="row"><div role="columnheader">Item</div><div role="columnheader">2024</div><div role="columnheader">2023</div></div>
				<div role="row"><div role="rowheader">Revenue</div><div role="cell">1,000</div><div role="cell">900</div></div>
				<div role="row"><div role="rowheader">Net income</div><div role="cell">200</div><div role="cell">180</div></div>
			</div>
			<div role="table" id="nested">
				<div role="row"><div role="columnheader">Key</div><div role="columnheader">Detail</div></div>
				<div role="row"><div role="cell">Outer</div><div role="cell"><div role="table"><div role="row"><div role="cell">Inner A</div><div role="cell">Inner B</div></div></div></div></div>
			</div>
			<table id="mixed">
				<tr><th>Key</th><th>Detail</th></tr>
				<tr><td>Mixed</td><td><div role="grid"><div role="row"><div role="gridcell">G1</div><div role="gridcell">G2</div></div></div></td></tr>
			</table>
			<div role="grid" id="spans">
				<div role="row"><div role="columnheader" aria-colspan="2">Fiscal</div><div role="columnheader">Note</div></div>
				<div role="row"><div role="rowheader" aria-rowspan="2">FY24</div><div role="gridcell">Q1</div><div role="gridcell">a</div></div>
				<div role="row"><div role="gridcell">Q2</div><div role="gridcell">b</div></div>
			</div>
			<div role="table" id="no-rows"><span>Loose table text</span> <span>more text</span></div>
			<div role="table" id="no-cells">
				<div role="row"><div>Name</div> <div>Age</div></div>
				<div role="row"><div>Alice</div> <div>30</div></div>
			</div>
			<div role="grid" id="secret">
				<div role="row"><div role="columnheader">Field</div><div role="columnheader">Value</div></div>
				<div role="row"><div role="rowheader">PIN</div><div role="gridcell"><span id="gridpin">Grid PIN</span> <div contenteditable="true" aria-labelledby="gridpin" style="-webkit-text-security: disc">grid-secret</div></div></div>
				<div role="row"><div role="rowheader">Code</div><div role="gridcell" contenteditable="true" aria-label="Cell code" style="-webkit-text-security: disc">cell-secret</div></div>
			</div>
		</body></html>`)
	})
	mux.HandleFunc("/md-table-edges", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><head><meta charset="utf-8"><style>[role=row] { display: flex; }</style></head><body>
			<div role="grid" id="textarea-cell">
				<div role="row"><div role="columnheader">Field</div><div role="columnheader">Value</div></div>
				<div role="row"><div role="rowheader">Code</div><textarea role="gridcell" aria-label="Grid code" autocomplete="one-time-code">123456</textarea></div>
			</div>
			<div role="grid" id="mixed-grid">
				<div>Q3 results</div>
				<div role="row"><div role="columnheader">Item</div><div role="columnheader">Value</div></div>
				<div role="row"><div role="rowheader">A</div><div role="gridcell">1</div><span>note</span></div>
				<div role="row"><span>Subtotal 42</span></div>
			</div>
			<table id="stacked">
				<tr><td>Item</td><td></td><td>2024</td><td></td><td></td><td>2023</td><td></td></tr>
				<tr><td>Revenue</td><td>$</td><td></td><td></td><td>$</td><td>56</td><td></td></tr>
				<tr><td>Margin</td><td></td><td>12.5</td><td>%</td><td></td><td></td><td>%</td></tr>
			</table>
			<table id="pct-header">
				<tr><th>Item</th><th>2024</th><th>2023</th><th>%</th></tr>
				<tr><td>Revenue</td><td>110</td><td>100</td><td>10</td></tr>
			</table>
			<table id="symbols">
				<tr><td>Item</td><td></td><td>Value</td><td></td></tr>
				<tr><td>Lone</td><td>$</td><td></td><td></td></tr>
				<tr><td>Euro</td><td>€</td><td>12</td><td></td></tr>
				<tr><td>Pound</td><td>£</td><td>7</td><td></td></tr>
				<tr><td>Change</td><td></td><td>(3.1</td><td>)%</td></tr>
			</table>
			<table id="paren">
				<tr><td>Loss</td><td>$</td><td>(</td><td>56</td><td>)</td></tr>
			</table>
			<table id="combined">
				<tr><td colspan="2" rowspan="2">Block</td><td>C</td></tr>
				<tr><td>D</td></tr>
				<tr><td>E</td><td>F</td><td>G</td></tr>
			</table>
			<table id="overrun">
				<tr><td rowspan="5">X</td><td>1</td></tr>
				<tr><td>2</td></tr>
			</table>
			<table id="overlap">
				<tr><td>A</td><td rowspan="2">B</td><td>C</td></tr>
				<tr><td colspan="3">W</td></tr>
			</table>
			<div role="treegrid" id="tree">
				<div role="row"><div role="columnheader">Name</div><div role="columnheader">Size</div></div>
				<div role="row" aria-level="1"><div role="gridcell">src</div><div role="gridcell">4</div></div>
				<div role="row" aria-hidden="true"><div role="gridcell">secret-dir</div><div role="gridcell">9</div></div>
			</div>
			<div role="Grid" id="caps">
				<div role="row"><div role="gridcell">Up</div><div role="gridcell">1</div></div>
			</div>
			<div role="grid presentation" id="multi">
				<div role="row"><div role="gridcell">Multi</div><div role="gridcell">2</div></div>
			</div>
		</body></html>`)
	})
	mux.HandleFunc("/md-amplified", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		var b strings.Builder
		b.WriteString(`<!DOCTYPE html><html><body><table id="amplified"><tr>`)
		for i := 0; i < 100; i++ {
			fmt.Fprintf(&b, `<td>H%d</td>`, i)
		}
		b.WriteString(`</tr>`)
		for i := 0; i < 400; i++ {
			fmt.Fprintf(&b, `<tr><td colspan="100">%s%d</td></tr>`, strings.Repeat("x", 40), i)
		}
		b.WriteString(`</table></body></html>`)
		fmt.Fprint(w, b.String())
	})
	mux.HandleFunc("/md-grid-cap", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		var b strings.Builder
		b.WriteString(`<!DOCTYPE html><html><body><table id="wide"><tr>`)
		for i := 0; i < 200; i++ {
			fmt.Fprintf(&b, `<td colspan="100">W%d</td>`, i)
		}
		b.WriteString(`</tr></table><table id="long">`)
		for i := 1; i <= 6000; i++ {
			fmt.Fprintf(&b, `<tr><td>R%d</td></tr>`, i)
		}
		b.WriteString(`</table><table id="wide150"><tr>`)
		for i := 0; i < 150; i++ {
			fmt.Fprintf(&b, `<td>C%d</td>`, i)
		}
		b.WriteString(`</tr></table><table id="clip"><tr><td colspan="60">A</td><td colspan="60">B</td></tr><tr>`)
		for i := 0; i < 150; i++ {
			fmt.Fprintf(&b, `<td>D%d</td>`, i)
		}
		b.WriteString(`</tr></table><table id="nested-long"><tr><td>Outer</td><td><table>`)
		for i := 1; i <= 5001; i++ {
			fmt.Fprintf(&b, `<tr><td>n%d</td></tr>`, i)
		}
		b.WriteString(`</table></td></tr></table><table id="empty-long">`)
		b.WriteString(strings.Repeat(`<tr><td></td></tr>`, 5001))
		b.WriteString(`</table></body></html>`)
		fmt.Fprint(w, b.String())
	})
	mux.HandleFunc("/md-hidden", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><body>
			<p>Visible paragraph</p>
			<p style="display:none">Hidden paragraph</p>
			<p style="visibility:hidden">Invisible paragraph</p>
			<div aria-hidden="true"><p>Aria hidden paragraph</p></div>
			<p>Shown <span aria-hidden="true">decorative icon</span>label</p>
			<script>var x = "script content";</script>
			<style>.foo { color: red; }</style>
			<p>Another visible paragraph</p>
		</body></html>`)
	})
	mux.HandleFunc("/md-structure", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><body>
			<p><a href="/about">About</a> and <a href="javascript:void(0)">Script link</a></p>
			<p><a href="/other#s2">Other part</a> and <a href="/md-structure">This page</a></p>
			<p><img src="/a.png" alt="Logo"></p>
			<h2><a href="/x">Docs</a></h2>
			<table id="outer">
				<tr><th>Key</th><th>Detail</th></tr>
				<tr><td>Outer row</td><td><table><tr><td>Inner A</td><td>Inner B</td></tr></table></td></tr>
				<tr><td>Linked</td><td><a href="/cell">Cell link</a></td></tr>
				<tr><td>Piped</td><td><table><tr><td><table><tr><td>a|b</td></tr></table></td></tr></table></td></tr>
			</table>
		</body></html>`)
	})
	mux.HandleFunc("/md-same-page", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><body>
			<p>Short: <a href="#s2">Part 2</a></p>
			<p>Full: <a href="/md-same-page#s2">Part 2</a></p>
			<p>Back: <a href="#">Top</a></p>
			<h2 id="s2">Second part</h2>
		</body></html>`)
	})
	mux.HandleFunc("/md-empty-links", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><body>
			<p>A <a href="/story" aria-label="Full story"></a> end</p>
			<p>B <a href="/story" title="Titled story"><svg width="8" height="8"></svg></a> end</p>
			<p>C <a href="/story"></a> end</p>
			<p>D <a href="#h2" aria-label="Permalink"></a> end</p>
			<p>E <a href="javascript:void(0)" aria-label="Menu"></a> end</p>
			<p>F <a href="/story" aria-label="Label">Text</a> end</p>
			<p>G <a href="/story" aria-label="  " title="Fallback title"></a> end</p>
			<p>H <b><a href="/story" aria-label="Rated 5* by users"></a></b> end</p>
			<h2 id="h2">Heading</h2>
		</body></html>`)
	})
	mux.HandleFunc("/md-data-image", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><body>
			<p>A <img alt="Logo" src="data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg=="> mark</p>
			<p>B <img alt="Logo" src="DATA:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg=="> mark</p>
			<p>C <img alt="" src="data:image/png;base64,AAAA"> mark</p>
			<p>D <img alt="Blob logo" src="blob:http://127.0.0.1/0b1c2d3e"> mark</p>
		</body></html>`)
	})
	mux.HandleFunc("/md-forms", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><body>
			<form>
				<label for="email">Email</label> <input id="email" type="email" value="a@b.c">
				<label><input type="checkbox" checked> Subscribe</label>
				<label><input type="checkbox"> Remember me</label>
				<label for="role">Role</label>
				<select id="role"><option value="a">Admin</option><option value="u" selected>User</option></select>
				<input type="search" aria-label="Search box" value="query">
				<input type="number" placeholder="Quantity" value="3">
				<span id="bio-label">Biography</span> <textarea aria-labelledby="bio-label">Hello there</textarea>
				<input type="radio" name="color" value="red">
				<input type="hidden" name="csrf" value="hidden-token-value">
				<label for="pw">Password</label> <input id="pw" type="password" value="hunter2-secret">
				<label for="pw2">Confirm</label> <input id="pw2" type="password">
				<label for="cur">Current</label> <input id="cur" type="text" autocomplete="current-password" value="shown-secret">
				<label for="otp">Login code</label> <input id="otp" type="text" autocomplete="one-time-code" value="981234">
				<label for="pin">PIN</label> <input id="pin" type="text" style="-webkit-text-security: disc" value="masked-pin">
				<label for="newpw">New</label> <input id="newpw" type="text" autocomplete="new-password" value="new-secret">
				<label for="ccn">Card</label> <input id="ccn" type="text" autocomplete="cc-number" value="4111111111111111">
				<label for="csc">CVC</label> <input id="csc" type="text" autocomplete="cc-csc" value="737">
				<label for="ccn2">Billing card</label> <input id="ccn2" type="text" autocomplete="section-a billing cc-number" value="5555444433331111">
				<label for="otp2">Code</label> <input id="otp2" type="text" autocomplete="One-Time-Code" value="246810">
				<label for="mail">Contact</label> <input id="mail" type="email" autocomplete="email" value="me@example.org">
				<label for="phrase">Recovery phrase</label> <textarea id="phrase" style="-webkit-text-security: disc">secret-phrase</textarea>
				<label for="otparea">Code area</label> <textarea id="otparea" autocomplete="one-time-code">135790</textarea>
				<label for="echo">Echo</label> <input id="echo" aria-labelledby="phrase">
				<pre>pre: <textarea style="-webkit-text-security: disc">pre-secret</textarea></pre>
				<p><code>code: <textarea autocomplete="one-time-code">code-secret</textarea></code></p>
				<span id="pinlbl">Custom PIN</span> <div contenteditable="true" aria-labelledby="pinlbl" style="-webkit-text-security: disc">typed-pin</div>
				<label>Wrapped PIN <div contenteditable="true" style="-webkit-text-security: disc">wrap-secret</div></label>
				<div id="pwed" contenteditable="true" style="-webkit-text-security: disc">labelled-secret</div> <input type="checkbox" aria-labelledby="pwed">
				<div id="pwbox">Box <span contenteditable="true" style="-webkit-text-security: disc">box-secret</span></div> <input type="checkbox" aria-labelledby="pwbox">
				<pre>pre-ed: <span contenteditable="true" style="-webkit-text-security: disc">pre-ed-secret</span></pre>
				<button type="button" id="savebtn">Save draft</button> <input id="draft" aria-labelledby="savebtn">
				<div style="-webkit-text-security: disc"><label><input type="checkbox" checked> Masked box</label> <button type="submit">Masked send</button></div>
				<button type="submit">Send</button>
				<input type="submit" value="Go">
			</form>
		</body></html>`)
	})
	mux.HandleFunc("/md-nested-code", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "<!DOCTYPE html><html><body>"+
			"<ol><li><pre>  indented\n    more</pre></li></ol>"+
			"<ol><li><p>step</p><pre>  sx</pre></li></ol>"+
			"<ul><li>outer<ul><li><pre>  ny</pre></li></ul></li></ul>"+
			"<blockquote><pre>  quoted</pre></blockquote>"+
			"<blockquote><ul><li><p>s</p><pre>  qx</pre></li></ul></blockquote>"+
			"<p>a   b</p>"+
			"<pre>  x</pre>"+
			"<p>c   d</p>"+
			"<pre>```\ncode\n```\n  after</pre>"+
			"<p>e   f</p>"+
			// Each group puts U+0000 in one element and U+0001 in a later one, with a
			// blank-line run between them. If a source were not cleaned, the pair would
			// become a code segment and the run would survive the tidy pass.
			`<p><span id="a1"></span></p><p>g1</p><p>h1</p><p><span id="b1"></span></p>`+
			`<p><code id="a2"></code></p><p>g2</p><p>h2</p><p><code id="b2"></code></p>`+
			`<p><img id="a3" src="/i.png"></p><p>g3</p><p>h3</p><p><img id="b3" src="/i.png"></p>`+
			`<p><input id="a4" aria-label="First"></p><p>g4</p><p>h4</p><p><input id="b4" aria-label="Second"></p>`+
			`<p><button id="a5">B</button></p><p>g5</p><p>h5</p><p><button id="b5">B</button></p>`+
			`<p><a id="a6">A</a></p><p>g6</p><p>h6</p><p><a id="b6">B</a></p>`+
			`<pre id="p7"></pre>`+
			"<script>"+
			"const nul = String.fromCharCode(0), soh = String.fromCharCode(1);"+
			"const $ = id => document.getElementById(id);"+
			"$('a1').textContent = 'x' + nul; $('b1').textContent = soh + 'x';"+
			"$('a2').textContent = 'c' + nul; $('b2').textContent = soh + 'c';"+
			"$('a3').alt = 'p' + nul; $('b3').alt = soh + 'p';"+
			"$('a4').value = 'v' + nul; $('b4').value = soh + 'v';"+
			"$('a5').setAttribute('aria-label', 'L' + nul); $('b5').setAttribute('aria-label', soh + 'M');"+
			"$('a6').setAttribute('href', 'https://a.example/' + nul); $('b6').setAttribute('href', 'https://b.example/' + soh);"+
			"$('p7').textContent = '  k' + soh + '  m';"+
			"</script>"+
			"</body></html>")
	})
	mux.HandleFunc("/md-shadow", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><body>
			<div id="host"><span>Slotted light text</span></div>
			<div id="host2"><p>Unslotted light text</p></div>
			<script>
				document.getElementById('host').attachShadow({mode: 'open'}).innerHTML =
					'<p>Shadow text before</p><slot></slot><p>Shadow text after</p>';
				document.getElementById('host2').attachShadow({mode: 'open'}).innerHTML =
					'<p>Second shadow root</p>';
			</script>
		</body></html>`)
	})
	mux.HandleFunc("/md-iframe", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><body>
			<p>Before frames</p>
			<iframe title="Payment form" src="/md-frame-pay"></iframe>
			<iframe src="/md-headings"></iframe>
			<iframe title="Ad" src="about:blank"></iframe>
			<iframe title="  " src="DATA:text/html,<p>Inline frame</p>"></iframe>
			<iframe title="Script" src="javascript:void(0)"></iframe>
			<iframe title="Doc" srcdoc="<p>Srcdoc frame</p>" src="/md-headings"></iframe>
			<iframe title="Inline doc" srcdoc="<p>Only srcdoc</p>"></iframe>
			<p>After frames</p>
		</body></html>`)
	})
	mux.HandleFunc("/md-frame-pay", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><body><p>Inside titled frame</p></body></html>`)
	})
	mux.HandleFunc("/md-code", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><body>
			<p>Use <code>fmt.Println</code> to print.</p>
			<pre><code>func main() {
	fmt.Println("hello")
}</code></pre>
		</body></html>`)
	})
	mux.HandleFunc("/md-code-lines", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><head><style>.line { display: block; }</style></head><body>`+
			`<pre id="spans"><code><span class="line">cd my-website</span><span class="line">  npm run start</span><span class="line">    <span>echo</span> done</span></code></pre>`+
			"<pre id=\"grid\"><code style=\"display:grid\"><span>a</span>\n<span>  b</span>\n<span>c</span>\n</code></pre>"+
			"<pre id=\"divs\"><code>  <div>one</div>\n  <div>  two</div>\n</code></pre>"+
			`<pre id="br">first<br>  second<br>third</pre>`+
			`<pre id="chrome"><button>Copy</button><code>let x = 1;<span style="display:none">hidden-code</span></code></pre>`+
			`<pre id="go" class="language-go">package main</pre>`+
			`<pre id="lang-code"><code class="lang-c++">int x;</code></pre>`+
			`<pre id="too-long" class="language-abcdefghijklmnopqrstuvwxyz1234">long</pre>`+
			`<pre id="bad-char" class="language-go.mod">bad</pre>`+
			`<pre id="both-lang" class="language-js"><code class="language-py">x</code></pre>`+
			`<pre id="second-code"><code>a</code><code class="language-rb">b</code></pre>`+
			"<pre id=\"tabs\"><code>\t<span class=\"line\">tabbed</span>\n\t<span class=\"line\">next</span></code></pre>"+
			`<pre id="hidden-line"><code><span class="line">one</span><span class="line" style="display:none">secret-line</span><span class="line">two</span></code></pre>`+
			`</body></html>`)
	})
	mux.HandleFunc("/md-table-parts", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><body>
			<table>
				<thead><tr><th>Head A</th><th>Head B</th><th>Head C</th></tr></thead>
				<tbody id="body">
					<tr id="row"><td>R1 a</td><td>R1 b</td><td>R1 c</td></tr>
					<tr><td>R2 a</td><td>R2 b</td><td>R2 c</td></tr>
				</tbody>
			</table>
			<table><tr><td id="cell"><a href="/doc">Doc link</a><p>First para</p><p>Second para</p></td></tr></table>
			<table>
				<tr id="hidden-row" style="display:none"><td>Hidden row text</td></tr>
				<tr><td id="hidden-cell" aria-hidden="true">Hidden cell text</td><td id="masked-cell" contenteditable="true" aria-label="Cell PIN" style="-webkit-text-security: disc">cell-pin-secret</td></tr>
			</table>
			<div id="stray"><p>Before stray</p></div>
			<script>
				const tr = document.createElement('tr');
				tr.innerHTML = '<td>Stray cell</td>';
				document.getElementById('stray').appendChild(tr);
			</script>
		</body></html>`)
	})
	mux.HandleFunc("/md-matches", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><body>
			<p class="m"></p><p class="m">Two</p><p class="m">Three</p><p class="m">Four</p><p class="m">Five</p>
			<p class="n">First full</p><p class="n">Second full</p><p class="n">Third full</p>
			<p id="lone"></p>
		</body></html>`)
	})
	mux.HandleFunc("/md-inline-marks", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><body>
			<p id="em-stars"><em>obj</em>, <em>*</em>, <em>**kw</em></p>
			<p id="em-nested"><em>see <strong>this</strong> and <a href="/a*b">that</a></em></p>
			<p id="em-code"><b><code>\*</code></b></p>
			<p id="em-symbols-nested"><em>a <strong>**</strong></em></p>
			<p id="strong-star"><strong>*</strong></p>
			<p id="supsub">x<sup>2</sup> H<sub>2</sub>O x<sup>n + 1</sup></p>
			<p id="cite">Claim<sup><a href="/other">[1]</a></sup></p>
			<p id="math-annotation">Ratio <math><semantics><mfrac><mi>a</mi><mi>b</mi></mfrac><annotation encoding="application/x-tex">\frac{a}{b}</annotation></semantics></math> end</p>
			<p id="math-alttext">Root <math alttext="\sqrt{x}"><msqrt><mi>x</mi></msqrt></math></p>
			<p id="math-hidden">Shown <span style="display:none"><math alttext="hidden-tex"><mi>h</mi></math></span> after</p>
			<p id="math-block">Block <math display="block" alttext="E=mc^2"><mi>E</mi></math></p>
			<p id="math-plain">Plain <math><mi>y</mi></math></p>
			<p id="math-other-ann">Alt <math alttext="z"><semantics><mi>z</mi><annotation encoding="text/plain">ignored</annotation></semantics></math></p>
			<p id="math-multiline">Sum <math><semantics><mi>s</mi><annotation encoding="application/x-tex">a +
				b</annotation></semantics></math></p>
			<p id="sup-empty">x<sup></sup> y<sub> </sub>z</p>
		</body></html>`)
	})
	mux.HandleFunc("/md-blockquote", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><body>
			<blockquote>This is a quoted passage from a famous author.</blockquote>
		</body></html>`)
	})
	mux.HandleFunc("/md-scoped", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><body>
			<header><h1>Page Header</h1></header>
			<main id="content">
				<h2>Main Content</h2>
				<p>Important text</p>
			</main>
			<footer>Footer text</footer>
		</body></html>`)
	})
	mux.HandleFunc("/titled", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><head><title>Quarterly Report</title></head><body><h1>Revenue</h1><p>Up 4%</p></body></html>`)
	})
	mux.HandleFunc("/redirect-to-titled", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/titled", http.StatusFound)
	})
	mux.HandleFunc("/denied", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `<!DOCTYPE html><html><head><title>Access Denied</title></head><body><h1>Access Denied</h1><p>You don't have permission to access this page.</p></body></html>`)
	})
	mux.HandleFunc("/challenge", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><head><title>Just a moment...</title></head><body><h1>Checking your browser before accessing the site.</h1></body></html>`)
	})
	mux.HandleFunc("/payment-required", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusPaymentRequired)
		fmt.Fprint(w, `<!DOCTYPE html><html><head><title>Payment Required</title></head><body><h1>Payment Required</h1><p>This site charges crawlers.</p></body></html>`)
	})
	mux.HandleFunc("/challenge-403", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `<!DOCTYPE html><html><head><title>Just a moment...</title></head><body><h1>Checking your browser before accessing the site.</h1></body></html>`)
	})
	mux.HandleFunc("/challenge-form", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><head><title>Example</title></head><body><form id="challenge-form"><p>Verify you are human</p></form></body></html>`)
	})
	mux.HandleFunc("/access-denied-short", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><head><title>Access Denied</title></head><body><p>Reference #18.abc</p></body></html>`)
	})
	mux.HandleFunc("/access-denied-long", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!DOCTYPE html><html><head><title>Access Denied</title></head><body><p>%s</p></body></html>`, strings.Repeat("An article about access control. ", 100))
	})
	mux.HandleFunc("/attention-required", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><head><title>Attention Required! | Cloudflare</title></head><body><h1>Sorry, you have been blocked</h1></body></html>`)
	})
	for path, markup := range map[string]string{
		"/cf-challenge-running": `<div id="cf-challenge-running">Checking</div>`,
		"/px-captcha":           `<div id="px-captcha">Press and hold</div>`,
		"/captcha-iframe":       `<p>Verify you are human</p><iframe src="/captcha-widget"></iframe>`,
	} {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprintf(w, `<!DOCTYPE html><html><head><title>Example</title></head><body>%s</body></html>`, markup)
		})
	}
	// The block-marker pages carry a short body, or with long=1 (and at
	// /sorry/about) 5000 characters of body text, past every short-page limit.
	blockMarkerPage := func(w http.ResponseWriter, title, extra string, long bool) {
		body := "Please verify that you are a person."
		if long {
			body = strings.Repeat("An ordinary article paragraph. ", 200)[:5000]
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!DOCTYPE html><html><head><title>%s</title></head><body><p>%s</p>%s</body></html>`, html.EscapeString(title), body, extra)
	}
	mux.HandleFunc("/captcha-iframe-long", func(w http.ResponseWriter, r *http.Request) {
		blockMarkerPage(w, "Example", `<iframe src="/captcha-widget"></iframe>`, true)
	})
	mux.HandleFunc("/block-title", func(w http.ResponseWriter, r *http.Request) {
		blockMarkerPage(w, r.URL.Query().Get("title"), "", r.URL.Query().Get("long") == "1")
	})
	mux.HandleFunc("/showcaptcha", func(w http.ResponseWriter, r *http.Request) {
		blockMarkerPage(w, "Example", "", false)
	})
	mux.HandleFunc("/sorry/", func(w http.ResponseWriter, r *http.Request) {
		blockMarkerPage(w, "Example", "", r.URL.Path == "/sorry/about")
	})
	for path, status := range map[string]int{"/empty-202": http.StatusAccepted, "/empty-200": http.StatusOK} {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
		})
	}
	// The boundary pages carry exactly n code points of body text, four of them
	// outside the BMP, so counting UTF-16 units would put both over the limit.
	for path, n := range map[string]int{"/access-denied-1999": 1999, "/access-denied-2000": 2000} {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprintf(w, `<!DOCTYPE html><html><head><title>Access Denied</title></head><body>%s%s</body></html>`, strings.Repeat("🔒", 4), strings.Repeat("x", n-4))
		})
	}
	mux.HandleFunc("/redirect-to-missing", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/missing", http.StatusFound)
	})
	mux.HandleFunc("/missing", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `<!DOCTYPE html><html><body><h1>Not Found</h1></body></html>`)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

// Integration tests require Playwright runtime to be installed.
// Run with: go test -tags=integration ./pkg/tools/...

// skipIfPlaywrightNotInstalled checks if Playwright is available and skips the test with
// helpful instructions if not.
func skipIfPlaywrightNotInstalled(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		return
	}
	errStr := err.Error()
	if strings.Contains(errStr, "please install the driver") ||
		strings.Contains(errStr, "executable file not found") ||
		strings.Contains(errStr, "Playwright") ||
		strings.Contains(errStr, "browser pool is not running") {
		t.Skipf("Playwright not installed or pool not started. Run 'task playwright:install' to install browsers.\nOriginal error: %v", err)
	}
}

func setupPoolAndManager(t *testing.T) (browser.BrowserPool, session.BrowserSessionManager) {
	t.Helper()
	pool := browser.NewBrowserPoolWithOptions(browser.PoolOptions{
		DefaultHeadless: true,
	})
	ctx := context.Background()
	if err := pool.Start(ctx); err != nil {
		skipIfPlaywrightNotInstalled(t, err)
		t.Fatalf("Failed to start pool: %v", err)
	}
	mgr := session.NewManager(pool)
	return pool, mgr
}

// openContexts returns how many browser contexts the pool has open, across
// browser types: one per session the manager holds.
func openContexts(pool browser.BrowserPool) int {
	n := 0
	for _, stats := range pool.Stats().Browsers {
		n += stats.ActiveContexts
	}
	return n
}

func TestSessionCreateToolIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())

	handler := SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true, nil)
	ctx := context.Background()

	t.Run("creates session with default options", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name:      "session_create",
				Arguments: map[string]any{},
			},
		}

		result, err := handler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}

		text := extractTextContent(result.Content)
		if !strings.HasPrefix(text, "Created session: sess-") {
			t.Errorf("Expected session ID in response, got: %s", text)
		}

		// Extract session ID and verify it exists
		sessionID := strings.TrimPrefix(text, "Created session: ")
		if _, found := mgr.GetSession(ctx, sessionID); !found {
			t.Errorf("Session %s not found in manager", sessionID)
		}

		// Clean up
		mgr.CloseSession(ctx, sessionID)
	})

	t.Run("creates session with chromium", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "session_create",
				Arguments: map[string]any{
					"browserType": "chromium",
				},
			},
		}

		result, err := handler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			skipIfPlaywrightNotInstalled(t, extractErrorFromResult(result))
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}

		text := extractTextContent(result.Content)
		sessionID := strings.TrimPrefix(text, "Created session: ")

		// Verify browser type
		if s, ok := mgr.GetSession(ctx, sessionID); !ok {
			t.Errorf("Session %s not found in manager", sessionID)
		} else if s.BrowserType != browser.BrowserChromium {
			t.Errorf("Expected chromium, got %s", s.BrowserType)
		}

		// Clean up
		mgr.CloseSession(ctx, sessionID)
	})

	t.Run("creates session with custom viewport", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "session_create",
				Arguments: map[string]any{
					"viewport": map[string]any{
						"width":  float64(1920),
						"height": float64(1080),
					},
				},
			},
		}

		result, err := handler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			skipIfPlaywrightNotInstalled(t, extractErrorFromResult(result))
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}

		text := extractTextContent(result.Content)
		sessionID := strings.TrimPrefix(text, "Created session: ")

		// Clean up
		mgr.CloseSession(ctx, sessionID)
	})

	t.Run("abandoned creations release their slots", func(t *testing.T) {
		const maxTotal = 20
		// A manager of its own, with a limit, on the same pool.
		limited := session.NewManagerWithOptions(pool, session.ManagerOptions{MaxTotal: maxTotal})
		create := SessionCreateHandler(limited, DefaultTimeoutConfig(), nil, true, nil)
		call := func(args map[string]any) *mcp.CallToolResult {
			t.Helper()
			result, err := create(ctx, mcp.CallToolRequest{Params: mcp.CallToolParams{Name: "session_create", Arguments: args}})
			if err != nil {
				t.Fatalf("handler returned error: %v", err)
			}
			return result
		}

		// Launch the engine first, so the short deadlines meet session
		// creation rather than the launch.
		warm := call(map[string]any{})
		if warm.IsError {
			skipIfPlaywrightNotInstalled(t, extractErrorFromResult(warm))
			t.Fatalf("session_create failed: %s", extractTextContent(warm.Content))
		}
		if err := limited.CloseSession(ctx, strings.TrimPrefix(extractTextContent(warm.Content), "Created session: ")); err != nil {
			t.Fatalf("CloseSession failed: %v", err)
		}

		var created []string
		defer func() {
			for _, id := range created {
				_ = limited.CloseSession(ctx, id)
			}
		}()
		timedOut := 0
		for range 20 {
			result := call(map[string]any{"timeout": float64(1)})
			if !result.IsError {
				// The browser answered within the millisecond.
				created = append(created, strings.TrimPrefix(extractTextContent(result.Content), "Created session: "))
				continue
			}
			timedOut++
		}
		// A run where every call succeeded held no slot; say so.
		t.Logf("%d of 20 session_create calls timed out", timedOut)
		for _, id := range created {
			_ = limited.CloseSession(ctx, id)
		}
		created = nil

		// Once the abandoned creations finish, every slot is free again:
		// maxTotal sessions fit, and the next is refused with no creation
		// still finishing.
		for start := time.Now(); len(created) < maxTotal; {
			result := call(map[string]any{})
			text := extractTextContent(result.Content)
			if !result.IsError {
				created = append(created, strings.TrimPrefix(text, "Created session: "))
				continue
			}
			if !strings.Contains(text, "still finishing") {
				t.Fatalf("session_create with %d sessions held = %q, want success or a slot held by a finishing creation", len(created), text)
			}
			if time.Since(start) > 30*time.Second {
				t.Fatalf("abandoned creations still hold slots after 30s: %q", text)
			}
			time.Sleep(50 * time.Millisecond)
		}
		over := call(map[string]any{})
		if text := extractTextContent(over.Content); !over.IsError || !strings.Contains(text, "Session limit reached") || strings.Contains(text, "still finishing") {
			t.Errorf("session_create past the limit = %q, want the limit error with no creation finishing", text)
		}
		if got := openContexts(pool); got != maxTotal {
			t.Errorf("pool has %d open contexts, want %d: one per held session and none left by the abandoned creations", got, maxTotal)
		}
	})
}

func TestSessionCloseToolIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())

	createHandler := SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true, nil)
	closeHandler := SessionCloseHandler(mgr, DefaultTimeoutConfig())
	ctx := context.Background()

	t.Run("closes session and its handle stops working", func(t *testing.T) {
		// Create a session
		createReq := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name:      "session_create",
				Arguments: map[string]any{},
			},
		}

		createResult, err := createHandler(ctx, createReq)
		if err != nil {
			t.Fatalf("Create handler returned error: %v", err)
		}
		if createResult.IsError {
			skipIfPlaywrightNotInstalled(t, extractErrorFromResult(createResult))
			t.Fatalf("Create failed: %s", extractTextContent(createResult.Content))
		}

		sessionID := strings.TrimPrefix(extractTextContent(createResult.Content), "Created session: ")

		// Close the session
		closeReq := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "session_close",
				Arguments: map[string]any{
					"sessionId": sessionID,
				},
			},
		}

		closeResult, err := closeHandler(ctx, closeReq)
		if err != nil {
			t.Fatalf("Close handler returned error: %v", err)
		}

		if closeResult.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(closeResult.Content))
		}

		text := extractTextContent(closeResult.Content)
		if !strings.Contains(text, sessionID) {
			t.Errorf("Expected session ID in close response, got: %s", text)
		}

		// The closed handle no longer names a session
		if _, ok := mgr.GetSession(ctx, sessionID); ok {
			t.Errorf("Session %s should have been removed", sessionID)
		}
		again, err := closeHandler(ctx, closeReq)
		if err != nil {
			t.Fatalf("Close handler returned error: %v", err)
		}
		if !again.IsError || !strings.Contains(extractTextContent(again.Content), "not found") {
			t.Errorf("second close = %s, want a not found error", extractTextContent(again.Content))
		}
	})

	t.Run("returns error for non-existent session", func(t *testing.T) {
		closeReq := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "session_close",
				Arguments: map[string]any{
					"sessionId": "sess-non-existent",
				},
			},
		}

		closeResult, err := closeHandler(ctx, closeReq)
		if err != nil {
			t.Fatalf("Close handler returned error: %v", err)
		}

		if !closeResult.IsError {
			t.Error("Expected error for non-existent session")
		}

		text := extractTextContent(closeResult.Content)
		if !strings.Contains(text, "not found") {
			t.Errorf("Expected 'not found' in error message, got: %s", text)
		}
	})
}

func TestFullSessionLifecycleIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())

	createHandler := SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true, nil)
	closeHandler := SessionCloseHandler(mgr, DefaultTimeoutConfig())
	evaluateHandler := EvaluateHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())
	ctx := context.Background()

	// alive reports whether a session answers a tool call by its handle.
	alive := func(t *testing.T, sessionID string) bool {
		t.Helper()
		result := callIntegrationTool(t, evaluateHandler, "evaluate", map[string]any{"sessionId": sessionID, "expression": "1 + 1"})
		if result.IsError {
			if !strings.Contains(extractTextContent(result.Content), "[-32001]") {
				t.Fatalf("evaluate failed with an error other than not found: %s", extractTextContent(result.Content))
			}
			return false
		}
		return true
	}
	create := func(t *testing.T, args map[string]any) string {
		t.Helper()
		result, err := createHandler(ctx, mcp.CallToolRequest{Params: mcp.CallToolParams{Name: "session_create", Arguments: args}})
		if err != nil || result.IsError {
			skipIfPlaywrightNotInstalled(t, extractErrorFromResult(result))
			t.Fatalf("Create session failed: %v", extractTextContent(result.Content))
		}
		return strings.TrimPrefix(extractTextContent(result.Content), "Created session: ")
	}
	closeSession := func(t *testing.T, sessionID string) {
		t.Helper()
		result, _ := closeHandler(ctx, mcp.CallToolRequest{Params: mcp.CallToolParams{Name: "session_close", Arguments: map[string]any{"sessionId": sessionID}}})
		if result.IsError {
			t.Errorf("Close session failed: %s", extractTextContent(result.Content))
		}
	}

	t.Run("full create -> use -> close flow", func(t *testing.T) {
		initialContexts := openContexts(pool)

		sessionID1 := create(t, map[string]any{"browserType": "chromium"})
		sessionID2 := create(t, map[string]any{})
		if n := openContexts(pool); n != initialContexts+2 {
			t.Errorf("Expected %d open contexts after create, got %d", initialContexts+2, n)
		}
		if !alive(t, sessionID1) || !alive(t, sessionID2) {
			t.Fatal("a created session does not answer by its handle")
		}

		closeSession(t, sessionID1)
		if alive(t, sessionID1) {
			t.Error("First session should have been removed")
		}
		if !alive(t, sessionID2) {
			t.Error("Second session should still exist")
		}

		closeSession(t, sessionID2)
		if alive(t, sessionID2) {
			t.Error("Second session should have been removed")
		}
		if n := openContexts(pool); n != initialContexts {
			t.Errorf("Expected %d open contexts at end, got %d", initialContexts, n)
		}
	})
}

// extractErrorFromResult extracts an error from a tool result for skip checking.
func extractErrorFromResult(result *mcp.CallToolResult) error {
	if result == nil || !result.IsError {
		return nil
	}
	text := extractTextContent(result.Content)
	return &resultError{message: text}
}

type resultError struct {
	message string
}

func (e *resultError) Error() string {
	return e.message
}

// TestNavigateToolIntegration tests the navigate tool with real browser instances.
func TestNavigateToolIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())

	createHandler := SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true, nil)
	navigateHandler := NavigateHandler(mgr, DefaultTimeoutConfig(), nil, nil)
	ctx := context.Background()

	// Create a session for all tests
	createReq := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name:      "session_create",
			Arguments: map[string]any{},
		},
	}
	createResult, err := createHandler(ctx, createReq)
	if err != nil {
		t.Fatalf("Create handler returned error: %v", err)
	}
	if createResult.IsError {
		skipIfPlaywrightNotInstalled(t, extractErrorFromResult(createResult))
		t.Fatalf("Create failed: %s", extractTextContent(createResult.Content))
	}
	sessionID := strings.TrimPrefix(extractTextContent(createResult.Content), "Created session: ")
	defer mgr.CloseSession(ctx, sessionID)

	t.Run("navigates to valid URL", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "navigate",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"url":       "about:blank",
				},
			},
		}

		result, err := navigateHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}

		text := extractTextContent(result.Content)
		if !strings.Contains(text, "Navigated to") {
			t.Errorf("Expected navigation success message, got: %s", text)
		}
	})

	t.Run("navigates with waitUntil option", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "navigate",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"url":       "about:blank",
					"waitUntil": "load",
				},
			},
		}

		result, err := navigateHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}
	})

	t.Run("pdf points to fetch", func(t *testing.T) {
		ts := startFetchTestServer(t)
		result := callIntegrationTool(t, navigateHandler, "navigate", map[string]any{"sessionId": sessionID, "url": ts.URL + "/report.pdf"})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32004]") || !strings.Contains(text, "use fetch to read it") {
			t.Fatalf("want [-32004] naming fetch, got %q", text)
		}
	})

	t.Run("returns error for invalid session", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "navigate",
				Arguments: map[string]any{
					"sessionId": "sess-invalid",
					"url":       "about:blank",
				},
			},
		}

		result, err := navigateHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if !result.IsError {
			t.Error("Expected error for invalid session")
		}

		text := extractTextContent(result.Content)
		if !strings.Contains(text, "[-32001]") {
			t.Errorf("Expected session not found error code, got: %s", text)
		}
	})

	t.Run("suspected block in summary", func(t *testing.T) {
		ts := startTestHTTPServer(t)
		// summaryJSON returns the raw state summary JSON navigate returns for path.
		summaryJSON := func(t *testing.T, path string) string {
			t.Helper()
			result := callIntegrationTool(t, navigateHandler, "navigate", map[string]any{"sessionId": sessionID, "url": ts.URL + path, "challengeWaitMs": 0})
			if result.IsError {
				t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
			}
			_, raw, ok := strings.Cut(extractTextContent(result.Content), "\n")
			if !ok {
				t.Fatalf("no state summary in %q", extractTextContent(result.Content))
			}
			return raw
		}

		raw := summaryJSON(t, "/challenge")
		if !strings.Contains(raw, `"suspectedBlock":"title \"Just a moment...\""`) {
			t.Errorf("summary = %s, want the challenge title as suspectedBlock", raw)
		}
		raw = summaryJSON(t, "/titled")
		if strings.Contains(raw, `"suspectedBlock"`) {
			t.Errorf("summary of an ordinary page has suspectedBlock: %s", raw)
		}
		if !strings.Contains(raw, `"httpStatus":200`) {
			t.Errorf("summary = %s, want httpStatus 200", raw)
		}
	})

	t.Run("challenge object", func(t *testing.T) {
		ts := startTestHTTPServer(t)
		result := callIntegrationTool(t, navigateHandler, "navigate", map[string]any{
			"sessionId": sessionID, "url": ts.URL + "/challenge", "challengeWaitMs": 0,
		})
		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}
		_, raw, _ := strings.Cut(extractTextContent(result.Content), "\n")
		for _, want := range []string{
			`"suspectedBlock":"title \"Just a moment...\""`,
			`"challenge":{"vendor":"cloudflare","kind":"managed"}`,
		} {
			if !strings.Contains(raw, want) {
				t.Errorf("summary = %s, want %s", raw, want)
			}
		}
	})

	t.Run("load timeout names the readable page", func(t *testing.T) {
		ts := startNotReadyServer(t)
		result := callIntegrationTool(t, navigateHandler, "navigate", map[string]any{"sessionId": sessionID, "url": ts.URL + "/never-loads", "timeout": float64(2000)})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32003]") || !strings.Contains(text, "loaded far enough to read") {
			t.Fatalf("result = %q (error %v), want [-32003] saying the page can be read", text, result.IsError)
		}
		if !strings.Contains(text, "extract_text") || !strings.Contains(text, "waitUntil domcontentloaded avoids the wait") {
			t.Errorf("hint in %q does not name extract_text and waitUntil domcontentloaded", text)
		}

		extract := ExtractTextHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())
		result = callIntegrationTool(t, extract, "extract_text", map[string]any{"sessionId": sessionID})
		if text := extractTextContent(result.Content); result.IsError || !strings.Contains(text, "Article text") {
			t.Errorf("extract_text = %q (error %v), want the page text", text, result.IsError)
		}
	})

	t.Run("load timeout with no new document", func(t *testing.T) {
		ts := startNotReadyServer(t)
		if result := callIntegrationTool(t, navigateHandler, "navigate", map[string]any{"sessionId": sessionID, "url": "data:text/html,<p>Earlier page</p>"}); result.IsError {
			t.Fatalf("navigate failed: %s", extractTextContent(result.Content))
		}
		result := callIntegrationTool(t, navigateHandler, "navigate", map[string]any{"sessionId": sessionID, "url": ts.URL + "/no-headers", "timeout": float64(1500)})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32003]") || strings.Contains(text, "loaded far enough to read") {
			t.Errorf("result = %q (error %v), want [-32003] with the usual hint", text, result.IsError)
		}
	})
}

// TestGoBackToolIntegration tests the go_back tool with real browser instances.
func TestGoBackToolIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())

	createHandler := SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true, nil)
	navigateHandler := NavigateHandler(mgr, DefaultTimeoutConfig(), nil, nil)
	goBackHandler := GoBackHandler(mgr, DefaultTimeoutConfig(), nil)
	ctx := context.Background()

	// Create a session
	createReq := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name:      "session_create",
			Arguments: map[string]any{},
		},
	}
	createResult, err := createHandler(ctx, createReq)
	if err != nil {
		t.Fatalf("Create handler returned error: %v", err)
	}
	if createResult.IsError {
		skipIfPlaywrightNotInstalled(t, extractErrorFromResult(createResult))
		t.Fatalf("Create failed: %s", extractTextContent(createResult.Content))
	}
	sessionID := strings.TrimPrefix(extractTextContent(createResult.Content), "Created session: ")
	defer mgr.CloseSession(ctx, sessionID)

	t.Run("returns no history message on fresh session", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "go_back",
				Arguments: map[string]any{
					"sessionId": sessionID,
				},
			},
		}

		result, err := goBackHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}

		text := extractTextContent(result.Content)
		if !strings.Contains(text, "No previous page") {
			t.Errorf("Expected 'No previous page' message, got: %s", text)
		}
	})

	t.Run("navigates back after page navigation", func(t *testing.T) {
		ts := startTestHTTPServer(t)

		// Navigate to first page
		navReq := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "navigate",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"url":       ts.URL + "/page1",
				},
			},
		}
		navigateHandler(ctx, navReq)

		// Navigate to second page
		navReq2 := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "navigate",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"url":       ts.URL + "/page2",
				},
			},
		}
		navigateHandler(ctx, navReq2)

		// Go back
		backReq := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "go_back",
				Arguments: map[string]any{
					"sessionId": sessionID,
				},
			},
		}

		result, err := goBackHandler(ctx, backReq)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}

		text := extractTextContent(result.Content)
		if !strings.Contains(text, "Navigated back") {
			t.Errorf("Expected 'Navigated back' message, got: %s", text)
		}
	})
}

// TestGoForwardToolIntegration tests the go_forward tool with real browser instances.
func TestGoForwardToolIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())

	createHandler := SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true, nil)
	navigateHandler := NavigateHandler(mgr, DefaultTimeoutConfig(), nil, nil)
	goBackHandler := GoBackHandler(mgr, DefaultTimeoutConfig(), nil)
	goForwardHandler := GoForwardHandler(mgr, DefaultTimeoutConfig(), nil)
	ctx := context.Background()

	// Create a session
	createReq := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name:      "session_create",
			Arguments: map[string]any{},
		},
	}
	createResult, err := createHandler(ctx, createReq)
	if err != nil {
		t.Fatalf("Create handler returned error: %v", err)
	}
	if createResult.IsError {
		skipIfPlaywrightNotInstalled(t, extractErrorFromResult(createResult))
		t.Fatalf("Create failed: %s", extractTextContent(createResult.Content))
	}
	sessionID := strings.TrimPrefix(extractTextContent(createResult.Content), "Created session: ")
	defer mgr.CloseSession(ctx, sessionID)

	t.Run("returns no history message on fresh session", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "go_forward",
				Arguments: map[string]any{
					"sessionId": sessionID,
				},
			},
		}

		result, err := goForwardHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}

		text := extractTextContent(result.Content)
		if !strings.Contains(text, "No forward page") {
			t.Errorf("Expected 'No forward page' message, got: %s", text)
		}
	})

	t.Run("navigates forward after go_back", func(t *testing.T) {
		ts := startTestHTTPServer(t)

		// Navigate to first page
		navReq := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "navigate",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"url":       ts.URL + "/page1",
				},
			},
		}
		navigateHandler(ctx, navReq)

		// Navigate to second page
		navReq2 := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "navigate",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"url":       ts.URL + "/page2",
				},
			},
		}
		navigateHandler(ctx, navReq2)

		// Go back
		backReq := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "go_back",
				Arguments: map[string]any{
					"sessionId": sessionID,
				},
			},
		}
		goBackHandler(ctx, backReq)

		// Go forward
		forwardReq := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "go_forward",
				Arguments: map[string]any{
					"sessionId": sessionID,
				},
			},
		}

		result, err := goForwardHandler(ctx, forwardReq)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}

		text := extractTextContent(result.Content)
		if !strings.Contains(text, "Navigated forward") {
			t.Errorf("Expected 'Navigated forward' message, got: %s", text)
		}
	})
}

// TestReloadToolIntegration tests the reload tool with real browser instances.
func TestReloadToolIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())

	createHandler := SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true, nil)
	navigateHandler := NavigateHandler(mgr, DefaultTimeoutConfig(), nil, nil)
	reloadHandler := ReloadHandler(mgr, DefaultTimeoutConfig(), nil)
	ctx := context.Background()

	// Create a session
	createReq := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name:      "session_create",
			Arguments: map[string]any{},
		},
	}
	createResult, err := createHandler(ctx, createReq)
	if err != nil {
		t.Fatalf("Create handler returned error: %v", err)
	}
	if createResult.IsError {
		skipIfPlaywrightNotInstalled(t, extractErrorFromResult(createResult))
		t.Fatalf("Create failed: %s", extractTextContent(createResult.Content))
	}
	sessionID := strings.TrimPrefix(extractTextContent(createResult.Content), "Created session: ")
	defer mgr.CloseSession(ctx, sessionID)

	// Navigate to a page first
	navReq := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name: "navigate",
			Arguments: map[string]any{
				"sessionId": sessionID,
				"url":       "about:blank",
			},
		},
	}
	navigateHandler(ctx, navReq)

	t.Run("reloads current page", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "reload",
				Arguments: map[string]any{
					"sessionId": sessionID,
				},
			},
		}

		result, err := reloadHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}

		text := extractTextContent(result.Content)
		if !strings.Contains(text, "Reloaded page") {
			t.Errorf("Expected 'Reloaded page' message, got: %s", text)
		}
	})

	t.Run("reloads with waitUntil option", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "reload",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"waitUntil": "domcontentloaded",
				},
			},
		}

		result, err := reloadHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}
	})
}

// TestNavigationFlowIntegration tests a complete navigation workflow.
func TestNavigationFlowIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())

	createHandler := SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true, nil)
	navigateHandler := NavigateHandler(mgr, DefaultTimeoutConfig(), nil, nil)
	goBackHandler := GoBackHandler(mgr, DefaultTimeoutConfig(), nil)
	goForwardHandler := GoForwardHandler(mgr, DefaultTimeoutConfig(), nil)
	reloadHandler := ReloadHandler(mgr, DefaultTimeoutConfig(), nil)
	ctx := context.Background()

	// Create a session
	createReq := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name:      "session_create",
			Arguments: map[string]any{},
		},
	}
	createResult, err := createHandler(ctx, createReq)
	if err != nil {
		t.Fatalf("Create handler returned error: %v", err)
	}
	if createResult.IsError {
		skipIfPlaywrightNotInstalled(t, extractErrorFromResult(createResult))
		t.Fatalf("Create failed: %s", extractTextContent(createResult.Content))
	}
	sessionID := strings.TrimPrefix(extractTextContent(createResult.Content), "Created session: ")
	defer mgr.CloseSession(ctx, sessionID)

	t.Run("full navigation flow: navigate -> navigate -> back -> forward -> reload", func(t *testing.T) {
		ts := startTestHTTPServer(t)

		// Step 1: Navigate to first page
		navReq1 := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "navigate",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"url":       ts.URL + "/page1",
				},
			},
		}
		result, _ := navigateHandler(ctx, navReq1)
		if result.IsError {
			t.Fatalf("Navigate to page 1 failed: %s", extractTextContent(result.Content))
		}

		// Step 2: Navigate to second page
		navReq2 := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "navigate",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"url":       ts.URL + "/page2",
				},
			},
		}
		result, _ = navigateHandler(ctx, navReq2)
		if result.IsError {
			t.Fatalf("Navigate to page 2 failed: %s", extractTextContent(result.Content))
		}

		// Step 3: Navigate to third page
		navReq3 := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "navigate",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"url":       ts.URL + "/page3",
				},
			},
		}
		result, _ = navigateHandler(ctx, navReq3)
		if result.IsError {
			t.Fatalf("Navigate to page 3 failed: %s", extractTextContent(result.Content))
		}

		// Step 4: Go back (should be at page 2)
		backReq := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "go_back",
				Arguments: map[string]any{
					"sessionId": sessionID,
				},
			},
		}
		result, _ = goBackHandler(ctx, backReq)
		if result.IsError {
			t.Fatalf("Go back failed: %s", extractTextContent(result.Content))
		}
		text := extractTextContent(result.Content)
		if !strings.Contains(text, "Navigated back") {
			t.Errorf("Expected back navigation message, got: %s", text)
		}

		// Step 5: Go forward (should be at page 3)
		forwardReq := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "go_forward",
				Arguments: map[string]any{
					"sessionId": sessionID,
				},
			},
		}
		result, _ = goForwardHandler(ctx, forwardReq)
		if result.IsError {
			t.Fatalf("Go forward failed: %s", extractTextContent(result.Content))
		}
		text = extractTextContent(result.Content)
		if !strings.Contains(text, "Navigated forward") {
			t.Errorf("Expected forward navigation message, got: %s", text)
		}

		// Step 6: Reload current page
		reloadReq := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "reload",
				Arguments: map[string]any{
					"sessionId": sessionID,
				},
			},
		}
		result, _ = reloadHandler(ctx, reloadReq)
		if result.IsError {
			t.Fatalf("Reload failed: %s", extractTextContent(result.Content))
		}
		text = extractTextContent(result.Content)
		if !strings.Contains(text, "Reloaded page") {
			t.Errorf("Expected reload message, got: %s", text)
		}
	})
}

// TestScreenshotToolIntegration tests the screenshot tool with real browser instances.
func TestScreenshotToolIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())

	createHandler := SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true, nil)
	navigateHandler := NavigateHandler(mgr, DefaultTimeoutConfig(), nil, nil)
	screenshotHandler := ScreenshotHandler(mgr, DefaultTimeoutConfig())
	ctx := context.Background()

	// Create a session
	createReq := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name:      "session_create",
			Arguments: map[string]any{},
		},
	}
	createResult, err := createHandler(ctx, createReq)
	if err != nil {
		t.Fatalf("Create handler returned error: %v", err)
	}
	if createResult.IsError {
		skipIfPlaywrightNotInstalled(t, extractErrorFromResult(createResult))
		t.Fatalf("Create failed: %s", extractTextContent(createResult.Content))
	}
	sessionID := strings.TrimPrefix(extractTextContent(createResult.Content), "Created session: ")
	defer mgr.CloseSession(ctx, sessionID)

	// Navigate to a test page
	navReq := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name: "navigate",
			Arguments: map[string]any{
				"sessionId": sessionID,
				"url":       "data:text/html,<h1>Screenshot Test</h1><p>Test content</p>",
			},
		},
	}
	navigateHandler(ctx, navReq)

	t.Run("captures page screenshot", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "screenshot",
				Arguments: map[string]any{
					"sessionId": sessionID,
				},
			},
		}

		result, err := screenshotHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}

		// Verify we got image content
		if len(result.Content) == 0 {
			t.Error("Expected content in result")
		}
	})

	t.Run("captures fullPage screenshot", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "screenshot",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"fullPage":  true,
				},
			},
		}

		result, err := screenshotHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}
	})

	t.Run("captures clip region", func(t *testing.T) {
		result, err := screenshotHandler(ctx, mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "screenshot",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"viewport":  map[string]any{"x": float64(10), "y": float64(20), "width": float64(120), "height": float64(45)},
				},
			},
		})
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}
		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}
		// The result is a caption and the image.
		var img *mcp.ImageContent
		for _, c := range result.Content {
			if ic, ok := mcp.AsImageContent(c); ok {
				img = ic
			}
		}
		if img == nil || img.MIMEType != "image/png" {
			t.Fatalf("result holds no PNG image: %+v", result.Content)
		}
		raw, err := base64.StdEncoding.DecodeString(img.Data)
		if err != nil {
			t.Fatalf("image data is not base64: %v", err)
		}
		cfg, err := png.DecodeConfig(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("image is not a PNG: %v", err)
		}
		if cfg.Width != 120 || cfg.Height != 45 {
			t.Errorf("PNG is %dx%d, want the 120x45 clip region", cfg.Width, cfg.Height)
		}
	})

	t.Run("element not ready in time returns timeout", func(t *testing.T) {
		navigateHandler(ctx, mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "navigate",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"url":       "data:text/html,<p id=hidden style=display:none>hidden</p>",
				},
			},
		})
		start := time.Now()
		result, err := screenshotHandler(ctx, mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "screenshot",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"selector":  "#hidden",
					"timeout":   float64(1000),
				},
			},
		})
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32003]") {
			t.Fatalf("result = %q (error %v), want [-32003] for an element that never becomes visible", text, result.IsError)
		}
		if elapsed := time.Since(start); elapsed > 10*time.Second {
			t.Errorf("screenshot took %v, want it bounded by the 1s call timeout", elapsed)
		}
	})

	t.Run("full page over the limit", func(t *testing.T) {
		navResult, err := navigateHandler(ctx, mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "navigate",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"url":       `data:text/html,<body style="margin:0"><div style="width:1280px;height:50000px;background:linear-gradient(red,blue)"></div></body>`,
				},
			},
		})
		if err != nil || navResult.IsError {
			t.Fatalf("navigate failed: %v %s", err, extractTextContent(navResult.Content))
		}
		result, err := screenshotHandler(ctx, mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name:      "screenshot",
				Arguments: map[string]any{"sessionId": sessionID, "fullPage": true},
			},
		})
		if err != nil || result.IsError {
			t.Fatalf("screenshot failed: %v %s", err, extractTextContent(result.Content))
		}
		var img *mcp.ImageContent
		var notice string
		for _, c := range result.Content {
			if ic, ok := mcp.AsImageContent(c); ok {
				img = ic
			}
			if tc, ok := mcp.AsTextContent(c); ok && strings.HasPrefix(tc.Text, "[truncated:") {
				notice = tc.Text
			}
		}
		if img == nil {
			t.Fatal("result has no image")
		}
		raw, err := base64.StdEncoding.DecodeString(img.Data)
		if err != nil {
			t.Fatalf("image is not base64: %v", err)
		}
		cfg, err := png.DecodeConfig(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("image is not a PNG: %v", err)
		}
		if cfg.Width != 1280 || cfg.Height != 13107 {
			t.Errorf("PNG is %dx%d, want 1280x13107", cfg.Width, cfg.Height)
		}
		if want := "[truncated: the page is 1280x50000 pixels; the image shows the top-left 1280x13107]"; notice != want {
			t.Errorf("notice = %q, want %q", notice, want)
		}
	})
}

// TestExtractTextToolIntegration tests the extract_text tool with real browser instances.
func TestExtractTextToolIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())

	createHandler := SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true, nil)
	navigateHandler := NavigateHandler(mgr, DefaultTimeoutConfig(), nil, nil)
	extractTextHandler := ExtractTextHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())
	ctx := context.Background()

	// Create a session
	createReq := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name:      "session_create",
			Arguments: map[string]any{},
		},
	}
	createResult, err := createHandler(ctx, createReq)
	if err != nil {
		t.Fatalf("Create handler returned error: %v", err)
	}
	if createResult.IsError {
		skipIfPlaywrightNotInstalled(t, extractErrorFromResult(createResult))
		t.Fatalf("Create failed: %s", extractTextContent(createResult.Content))
	}
	sessionID := strings.TrimPrefix(extractTextContent(createResult.Content), "Created session: ")
	defer mgr.CloseSession(ctx, sessionID)

	// Navigate to a test page with structured content
	navReq := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name: "navigate",
			Arguments: map[string]any{
				"sessionId": sessionID,
				"url":       "data:text/html,<html><body><h1>Title</h1><p>Paragraph text</p><div><span>Nested content</span></div></body></html>",
			},
		},
	}
	navigateHandler(ctx, navReq)

	t.Run("extracts text from body", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "extract_text",
				Arguments: map[string]any{
					"sessionId": sessionID,
				},
			},
		}

		result, err := extractTextHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}

		text := extractTextContent(result.Content)
		if !strings.Contains(text, "Title") {
			t.Errorf("Expected 'Title' in response, got: %s", text)
		}
		if !strings.Contains(text, "Paragraph text") {
			t.Errorf("Expected 'Paragraph text' in response, got: %s", text)
		}
	})

	t.Run("extracts text from specific selector", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "extract_text",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"selector":  "h1",
				},
			},
		}

		result, err := extractTextHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}

		text := extractTextContent(result.Content)
		if !strings.Contains(text, "Title") {
			t.Errorf("Expected 'Title' in response, got: %s", text)
		}
	})

	t.Run("returns error for non-matching selector", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "extract_text",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"selector":  "#non-existent-element",
				},
			},
		}

		result, err := extractTextHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if !result.IsError {
			t.Error("Expected error for non-matching selector")
		}

		text := extractTextContent(result.Content)
		if !strings.Contains(text, "[-32002]") {
			t.Errorf("Expected element not found error code, got: %s", text)
		}
	})

	t.Run("role selector", func(t *testing.T) {
		navigateHandler(ctx, mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "navigate",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"url":       "data:text/html,<html><body><nav>Site menu</nav><main><h1>Main heading</h1><p>Main body</p></main><footer>Site footer</footer></body></html>",
				},
			},
		})

		result, err := extractTextHandler(ctx, mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name:      "extract_text",
				Arguments: map[string]any{"sessionId": sessionID, "selector": "role=main"},
			},
		})
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}
		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}

		text := extractTextContent(result.Content)
		if !strings.Contains(text, "# Main heading") || !strings.Contains(text, "Main body") {
			t.Errorf("Expected the main landmark's text, got: %s", text)
		}
		if strings.Contains(text, "Site menu") || strings.Contains(text, "Site footer") {
			t.Errorf("Expected only the main landmark, got: %s", text)
		}
	})

	// partsText reads the /md-table-parts page through extract_text with selector
	// and returns the markdown block.
	partsServer := startTestHTTPServer(t)
	partsID := openSessionAt(t, mgr, partsServer.URL+"/md-table-parts")
	partsText := func(t *testing.T, selector string) string {
		t.Helper()
		result := callIntegrationTool(t, extractTextHandler, "extract_text", map[string]any{"sessionId": partsID, "selector": selector})
		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}
		return integrationTextBlocks(t, result)[0]
	}

	t.Run("table cell as root", func(t *testing.T) {
		want := "[Doc link](" + partsServer.URL + "/doc)\n\nFirst para\n\nSecond para"
		if text := partsText(t, "#cell"); text != want {
			t.Errorf("text = %q, want %q", text, want)
		}
	})

	t.Run("table row as root", func(t *testing.T) {
		if text, want := partsText(t, "#row"), "| R1 a | R1 b | R1 c |\n| --- | --- | --- |"; text != want {
			t.Errorf("text = %q, want %q", text, want)
		}
	})

	t.Run("table section as root", func(t *testing.T) {
		text := partsText(t, "#body")
		if want := "| R1 a | R1 b | R1 c |\n| --- | --- | --- |\n| R2 a | R2 b | R2 c |"; text != want {
			t.Errorf("text = %q, want %q", text, want)
		}
		if strings.Contains(text, "Head") {
			t.Errorf("Expected none of the thead text, got %q", text)
		}
		if text, want := partsText(t, "thead"), "| Head A | Head B | Head C |\n| --- | --- | --- |"; text != want {
			t.Errorf("thead: text = %q, want %q", text, want)
		}
	})

	t.Run("hidden or masked table part as root", func(t *testing.T) {
		for _, selector := range []string{"#hidden-row", "#hidden-cell"} {
			if text, want := partsText(t, selector), "The element matched by the selector has no visible text."; text != want {
				t.Errorf("%s: text = %q, want %q", selector, text, want)
			}
		}
		if text, want := partsText(t, "#masked-cell"), `[password "Cell PIN": set]`; text != want {
			t.Errorf("masked cell: text = %q, want %q", text, want)
		}
	})

	t.Run("empty first match", func(t *testing.T) {
		id := openSessionAt(t, mgr, partsServer.URL+"/md-matches")
		result := callIntegrationTool(t, extractTextHandler, "extract_text", map[string]any{"sessionId": id, "selector": "p.m"})
		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}
		blocks := integrationTextBlocks(t, result)
		want := "The element matched by the selector has no visible text. The selector matched 5 elements; only the first is read."
		if len(blocks) != 2 || blocks[0] != want {
			t.Fatalf("blocks = %q, want the selector message and the source block", blocks)
		}
		if !strings.Contains(blocks[1], `"matchedElements":5`) {
			t.Errorf("source block lacks matchedElements 5: %s", blocks[1])
		}

		lone := integrationTextBlocks(t, callIntegrationTool(t, extractTextHandler, "extract_text", map[string]any{"sessionId": id, "selector": "#lone"}))
		if lone[0] != "The element matched by the selector has no visible text." {
			t.Errorf("single empty match: text = %q", lone[0])
		}
	})

	t.Run("stray table row", func(t *testing.T) {
		if text := partsText(t, "#stray"); text != "Before stray" {
			t.Errorf("text = %q, want only the paragraph; a tr below the root renders nothing", text)
		}
	})

	t.Run("source block", func(t *testing.T) {
		ts := startTestHTTPServer(t)
		titledID := openSessionAt(t, mgr, ts.URL+"/titled")
		result := callIntegrationTool(t, extractTextHandler, "extract_text", map[string]any{"sessionId": titledID})
		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}
		blocks := integrationTextBlocks(t, result)
		if len(blocks) != 2 {
			t.Fatalf("got %d blocks, want markdown and source block: %q", len(blocks), blocks)
		}
		if !strings.Contains(blocks[0], "# Revenue") || !strings.Contains(blocks[0], "Up 4%") {
			t.Errorf("first block is not the page markdown: %q", blocks[0])
		}
		var fields map[string]any
		if err := json.Unmarshal([]byte(blocks[1]), &fields); err != nil {
			t.Fatalf("last block is not JSON: %v\n%s", err, blocks[1])
		}
		for _, key := range []string{"url", "title", "fetchedAt", "totalChars", "contentHash"} {
			if _, ok := fields[key]; !ok {
				t.Errorf("source block lacks %s: %s", key, blocks[1])
			}
		}
		if _, ok := fields["suspectedBlock"]; ok {
			t.Errorf("source block has suspectedBlock on a normal extract_text page: %s", blocks[1])
		}
		if _, ok := fields["matchedElements"]; ok {
			t.Errorf("source block has matchedElements with no selector: %s", blocks[1])
		}
		single := integrationTextBlocks(t, callIntegrationTool(t, extractTextHandler, "extract_text", map[string]any{"sessionId": titledID, "selector": "h1"}))
		if strings.Contains(single[len(single)-1], "matchedElements") {
			t.Errorf("source block has matchedElements for a selector matching one element: %s", single[len(single)-1])
		}
		src := decodeSourceBlock(t, blocks[1])
		if src.HTTPStatus == nil || *src.HTTPStatus != http.StatusOK {
			t.Errorf("httpStatus = %v, want 200: %s", src.HTTPStatus, blocks[1])
		}

		deniedID := openSessionAt(t, mgr, ts.URL+"/denied")
		denied := callIntegrationTool(t, extractTextHandler, "extract_text", map[string]any{"sessionId": deniedID})
		if denied.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(denied.Content))
		}
		deniedBlocks := integrationTextBlocks(t, denied)
		deniedSrc := decodeSourceBlock(t, deniedBlocks[len(deniedBlocks)-1])
		if deniedSrc.HTTPStatus == nil || *deniedSrc.HTTPStatus != http.StatusForbidden {
			t.Errorf("httpStatus = %v, want 403: %s", deniedSrc.HTTPStatus, deniedBlocks[len(deniedBlocks)-1])
		}
		if src.URL != ts.URL+"/titled" || src.Title == nil || *src.Title != "Quarterly Report" {
			t.Errorf("url/title = %q/%v", src.URL, src.Title)
		}
		if src.TotalChars != len([]rune(blocks[0])) || src.ContentHash != contentHash(blocks[0]) {
			t.Errorf("totalChars/contentHash = %d/%s, want %d/%s", src.TotalChars, src.ContentHash, len([]rune(blocks[0])), contentHash(blocks[0]))
		}
		if _, err := time.Parse(time.RFC3339, src.FetchedAt); err != nil {
			t.Errorf("fetchedAt %q is not RFC 3339: %v", src.FetchedAt, err)
		}
	})

	t.Run("challenge title flagged", func(t *testing.T) {
		ts := startTestHTTPServer(t)
		for _, tc := range []struct {
			path       string
			selector   string // empty means no selector argument
			wantReason string // empty means no suspectedBlock field
		}{
			{"/challenge", "", `title "Just a moment..."`},
			{"/attention-required", "", `title starts with "Attention Required!"`},
			{"/challenge-form", "", "element #challenge-form"},
			{"/cf-challenge-running", "", "element #cf-challenge-running"},
			{"/px-captcha", "", "element #px-captcha"},
			{"/captcha-iframe", "", `element iframe[src*="captcha"]`},
			{"/access-denied-short", "", `title "Access Denied" with`},
			{"/access-denied-1999", "", `title "Access Denied" with 1999 characters`},
			{"/access-denied-2000", "", ""},
			{"/access-denied-long", "", ""},
			{"/captcha-iframe-long", "", ""},
			{"/captcha-iframe-long", "p", ""},
			{"/block-title?title=Client+Challenge", "", `title "Client Challenge" with`},
			{"/block-title?title=Client+Challenge&long=1", "", ""},
			{"/block-title?title=Are+you+not+a+robot%3F", "", `title "Are you not a robot?" with`},
			{"/block-title?title=Are+you+not+a+robot%3F&long=1", "", ""},
			{"/block-title?title=Access+to+this+page+has+been+denied", "", `title "Access to this page has been denied" with`},
			{"/block-title?title=Access+to+this+page+has+been+denied&long=1", "", ""},
			{"/block-title?title=Robot+or+human%3F", "", `title "Robot or human?" with`},
			{"/block-title?title=Robot+or+human%3F&long=1", "", ""},
			{"/block-title?title=Blocked%3A+Undeclared+Automated+Tool+detected", "", `title contains "Undeclared Automated Tool" with`},
			{"/block-title?title=Blocked%3A+Undeclared+Automated+Tool+detected&long=1", "", ""},
			{"/showcaptcha?x=1", "", `path starts with "/showcaptcha" with`},
			{"/sorry/about", "", ""},
		} {
			t.Run(tc.path+" "+tc.selector, func(t *testing.T) {
				id := openSessionAt(t, mgr, ts.URL+tc.path)
				args := map[string]any{"sessionId": id}
				if tc.selector != "" {
					args["selector"] = tc.selector
				}
				result := callIntegrationTool(t, extractTextHandler, "extract_text", args)
				if result.IsError {
					t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
				}
				blocks := integrationTextBlocks(t, result)
				if len(blocks) != 2 || blocks[0] == "" {
					t.Fatalf("blocks = %q, want the page text and the source block", blocks)
				}
				src := decodeSourceBlock(t, blocks[len(blocks)-1])
				if tc.wantReason == "" {
					if src.SuspectedBlock != "" {
						t.Errorf("suspectedBlock = %q, want none", src.SuspectedBlock)
					}
					return
				}
				if !strings.HasPrefix(src.SuspectedBlock, tc.wantReason) {
					t.Errorf("suspectedBlock = %q, want a reason starting %q", src.SuspectedBlock, tc.wantReason)
				}
			})
		}
	})
}

// TestGetHTMLToolIntegration tests the get_html tool with real browser instances.
func TestGetHTMLToolIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())

	createHandler := SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true, nil)
	navigateHandler := NavigateHandler(mgr, DefaultTimeoutConfig(), nil, nil)
	getHTMLHandler := GetHTMLHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())
	ctx := context.Background()

	// Create a session
	createReq := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name:      "session_create",
			Arguments: map[string]any{},
		},
	}
	createResult, err := createHandler(ctx, createReq)
	if err != nil {
		t.Fatalf("Create handler returned error: %v", err)
	}
	if createResult.IsError {
		skipIfPlaywrightNotInstalled(t, extractErrorFromResult(createResult))
		t.Fatalf("Create failed: %s", extractTextContent(createResult.Content))
	}
	sessionID := strings.TrimPrefix(extractTextContent(createResult.Content), "Created session: ")
	defer mgr.CloseSession(ctx, sessionID)

	// Navigate to a test page
	navReq := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name: "navigate",
			Arguments: map[string]any{
				"sessionId": sessionID,
				"url":       "data:text/html,<html><body><div id=\"content\"><p>Test paragraph</p></div></body></html>",
			},
		},
	}
	navigateHandler(ctx, navReq)

	t.Run("gets full page HTML", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "get_html",
				Arguments: map[string]any{
					"sessionId": sessionID,
				},
			},
		}

		result, err := getHTMLHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}

		text := extractTextContent(result.Content)
		if !strings.Contains(text, "Test paragraph") {
			t.Errorf("Expected 'Test paragraph' in HTML, got: %s", text)
		}
	})

	t.Run("gets element innerHTML", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "get_html",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"selector":  "#content",
				},
			},
		}

		result, err := getHTMLHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}

		text := extractTextContent(result.Content)
		if !strings.Contains(text, "<p>Test paragraph</p>") {
			t.Errorf("Expected '<p>Test paragraph</p>' in innerHTML, got: %s", text)
		}
	})

	t.Run("gets element outerHTML", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "get_html",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"selector":  "#content",
					"outer":     true,
				},
			},
		}

		result, err := getHTMLHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}

		text := extractTextContent(result.Content)
		if !strings.Contains(text, "id=\"content\"") {
			t.Errorf("Expected 'id=\"content\"' in outerHTML, got: %s", text)
		}
	})

	t.Run("text selector", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "get_html",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"selector":  "text=Test paragraph",
					"outer":     true,
				},
			},
		}

		result, err := getHTMLHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}
		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}
		if text := extractTextContent(result.Content); text != "<p>Test paragraph</p>" {
			t.Errorf("got %q, want the paragraph's outerHTML", text)
		}
	})
}

// TestEvaluateToolIntegration tests the evaluate tool with real browser instances.
func TestEvaluateToolIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())

	createHandler := SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true, nil)
	navigateHandler := NavigateHandler(mgr, DefaultTimeoutConfig(), nil, nil)
	evaluateHandler := EvaluateHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())
	ctx := context.Background()

	// Create a session
	createReq := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name:      "session_create",
			Arguments: map[string]any{},
		},
	}
	createResult, err := createHandler(ctx, createReq)
	if err != nil {
		t.Fatalf("Create handler returned error: %v", err)
	}
	if createResult.IsError {
		skipIfPlaywrightNotInstalled(t, extractErrorFromResult(createResult))
		t.Fatalf("Create failed: %s", extractTextContent(createResult.Content))
	}
	sessionID := strings.TrimPrefix(extractTextContent(createResult.Content), "Created session: ")
	defer mgr.CloseSession(ctx, sessionID)

	// Navigate to a test page
	navReq := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name: "navigate",
			Arguments: map[string]any{
				"sessionId": sessionID,
				"url":       "data:text/html,<html><body><h1 id=\"title\">Hello World</h1></body></html>",
			},
		},
	}
	navigateHandler(ctx, navReq)

	t.Run("evaluates simple expression", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "evaluate",
				Arguments: map[string]any{
					"sessionId":  sessionID,
					"expression": "1 + 2",
				},
			},
		}

		result, err := evaluateHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}

		text := extractTextContent(result.Content)
		if text != "3" {
			t.Errorf("Expected '3', got: %s", text)
		}
	})

	t.Run("evaluates DOM query", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "evaluate",
				Arguments: map[string]any{
					"sessionId":  sessionID,
					"expression": "document.getElementById('title').textContent",
				},
			},
		}

		result, err := evaluateHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}

		text := extractTextContent(result.Content)
		if !strings.Contains(text, "Hello World") {
			t.Errorf("Expected 'Hello World' in response, got: %s", text)
		}
	})

	t.Run("returns object as JSON", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "evaluate",
				Arguments: map[string]any{
					"sessionId":  sessionID,
					"expression": "({ name: 'test', value: 42 })",
				},
			},
		}

		result, err := evaluateHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}

		text := extractTextContent(result.Content)
		var obj map[string]interface{}
		if err := json.Unmarshal([]byte(text), &obj); err != nil {
			t.Fatalf("Failed to parse JSON response: %v", err)
		}
		if obj["name"] != "test" || obj["value"] != float64(42) {
			t.Errorf("Unexpected object values: %v", obj)
		}
	})

	// evalText runs expression and returns the result's text and whether it
	// is an error.
	evalText := func(t *testing.T, expression string) (string, bool) {
		t.Helper()
		result, err := evaluateHandler(ctx, mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name:      "evaluate",
				Arguments: map[string]any{"sessionId": sessionID, "expression": expression},
			},
		})
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}
		return extractTextContent(result.Content), result.IsError
	}

	t.Run("object JSON is exact", func(t *testing.T) {
		if text, isErr := evalText(t, "({name:'test',value:42})"); isErr || text != `{"name":"test","value":42}` {
			t.Errorf("result = %q, want {\"name\":\"test\",\"value\":42}", text)
		}
	})

	t.Run("undefined is null", func(t *testing.T) {
		if text, isErr := evalText(t, "undefined"); isErr || text != "null" {
			t.Errorf("result = %q, want null", text)
		}
	})

	t.Run("result text follows JSON.stringify", func(t *testing.T) {
		for _, tc := range []struct {
			expression string
			want       string
		}{
			{`"<b>"`, `"<b>"`},
			{"NaN", "null"},
			{"Infinity", "null"},
			{"new Date(0)", `"1970-01-01T00:00:00.000Z"`},
			{"document.body", "{}"},
		} {
			if text, isErr := evalText(t, tc.expression); isErr || text != tc.want {
				t.Errorf("%s = %q (error %v), want %s", tc.expression, text, isErr, tc.want)
			}
		}
		for _, expression := range []string{"10n", "(() => { const o = {}; o.self = o; return o; })()"} {
			if text, isErr := evalText(t, expression); !isErr || !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, "(parameter: expression)") {
				t.Errorf("%s = %q, want [-32602] on expression", expression, text)
			}
		}
	})
}

// TestQuerySelectorToolIntegration tests the query_selector tool with real browser instances.
func TestQuerySelectorToolIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())

	createHandler := SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true, nil)
	navigateHandler := NavigateHandler(mgr, DefaultTimeoutConfig(), nil, nil)
	querySelectorHandler := QuerySelectorHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())
	ctx := context.Background()

	// Create a session
	createReq := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name:      "session_create",
			Arguments: map[string]any{},
		},
	}
	createResult, err := createHandler(ctx, createReq)
	if err != nil {
		t.Fatalf("Create handler returned error: %v", err)
	}
	if createResult.IsError {
		skipIfPlaywrightNotInstalled(t, extractErrorFromResult(createResult))
		t.Fatalf("Create failed: %s", extractTextContent(createResult.Content))
	}
	sessionID := strings.TrimPrefix(extractTextContent(createResult.Content), "Created session: ")
	defer mgr.CloseSession(ctx, sessionID)

	// Navigate to a test page with multiple elements
	navReq := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name: "navigate",
			Arguments: map[string]any{
				"sessionId": sessionID,
				"url":       "data:text/html,<html><body><button id=\"btn1\" class=\"primary\">Submit</button><button id=\"btn2\" class=\"secondary\">Cancel</button></body></html>",
			},
		},
	}
	navigateHandler(ctx, navReq)

	t.Run("queries single element", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "query_selector",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"selector":  "#btn1",
				},
			},
		}

		result, err := querySelectorHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}

		text := extractTextContent(result.Content)
		var info ElementInfo
		if err := json.Unmarshal([]byte(text), &info); err != nil {
			t.Fatalf("Failed to parse response: %v", err)
		}

		if info.Tag != "button" {
			t.Errorf("Expected tag 'button', got '%s'", info.Tag)
		}
		if info.Attributes["id"] != "btn1" {
			t.Errorf("Expected id 'btn1', got '%s'", info.Attributes["id"])
		}
	})

	t.Run("queries all matching elements", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "query_selector",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"selector":  "button",
					"all":       true,
				},
			},
		}

		result, err := querySelectorHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}

		text := extractTextContent(result.Content)
		var infos []ElementInfo
		if err := json.Unmarshal([]byte(text), &infos); err != nil {
			t.Fatalf("Failed to parse response: %v", err)
		}

		if len(infos) != 2 {
			t.Errorf("Expected 2 buttons, got %d", len(infos))
		}
	})

	t.Run("returns error for non-matching selector", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "query_selector",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"selector":  "#non-existent",
				},
			},
		}

		result, err := querySelectorHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if !result.IsError {
			t.Error("Expected error for non-matching selector")
		}

		text := extractTextContent(result.Content)
		if !strings.Contains(text, "[-32002]") {
			t.Errorf("Expected element not found error code, got: %s", text)
		}
	})
}

// TestGetAccessibilityTreeToolIntegration tests the get_accessibility_tree tool with real browser instances.
func TestGetAccessibilityTreeToolIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())

	createHandler := SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true, nil)
	navigateHandler := NavigateHandler(mgr, DefaultTimeoutConfig(), nil, nil)
	accessibilityHandler := GetAccessibilityTreeHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())
	ctx := context.Background()

	// Create a session
	createReq := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name:      "session_create",
			Arguments: map[string]any{},
		},
	}
	createResult, err := createHandler(ctx, createReq)
	if err != nil {
		t.Fatalf("Create handler returned error: %v", err)
	}
	if createResult.IsError {
		skipIfPlaywrightNotInstalled(t, extractErrorFromResult(createResult))
		t.Fatalf("Create failed: %s", extractTextContent(createResult.Content))
	}
	sessionID := strings.TrimPrefix(extractTextContent(createResult.Content), "Created session: ")
	defer mgr.CloseSession(ctx, sessionID)

	// Navigate to a test page with accessible elements
	ts := startTestHTTPServer(t)
	navReq := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name: "navigate",
			Arguments: map[string]any{
				"sessionId": sessionID,
				"url":       ts.URL + "/accessible",
			},
		},
	}
	navigateHandler(ctx, navReq)

	t.Run("gets accessibility tree", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "get_accessibility_tree",
				Arguments: map[string]any{
					"sessionId": sessionID,
				},
			},
		}

		result, err := accessibilityHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}

		text := extractTextContent(result.Content)

		// The snapshot is YAML, not JSON
		var asJSON any
		if json.Unmarshal([]byte(text), &asJSON) == nil {
			t.Fatalf("Expected a YAML snapshot, got JSON: %s", text)
		}

		// Elements appear as "- <role> "<name>" [ref=e<n>]" lines
		lineRe := regexp.MustCompile(`(?m)^\s*- (\w+) "([^"]*)"(?: \[[^\]]+\])* \[ref=e\d+\]`)
		for _, want := range []struct{ role, name string }{
			{"button", "Submit Form"},
			{"link", "Home"},
			{"heading", "Title"},
		} {
			found := false
			for _, m := range lineRe.FindAllStringSubmatch(text, -1) {
				if m[1] == want.role && m[2] == want.name {
					found = true
				}
			}
			if !found {
				t.Errorf("Expected a line '- %s \"%s\" [ref=e<n>]' in snapshot:\n%s", want.role, want.name, text)
			}
		}
	})

	t.Run("scoped selector", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "get_accessibility_tree",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"selector":  "main",
				},
			},
		}
		result, err := accessibilityHandler(ctx, req)
		if err != nil || result.IsError {
			t.Fatalf("Expected success, got: %v %s", err, extractTextContent(result.Content))
		}
		text := extractTextContent(result.Content)
		if !strings.Contains(text, `button "Submit Form"`) {
			t.Errorf("Expected the button inside main, got:\n%s", text)
		}
		if strings.Contains(text, `link "Home"`) {
			t.Errorf("Expected the nav link outside main to be left out, got:\n%s", text)
		}
	})

	t.Run("scoped selector missing", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "get_accessibility_tree",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"selector":  "#does-not-exist",
				},
			},
		}
		start := time.Now()
		result, err := accessibilityHandler(ctx, req)
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32002]") {
			t.Fatalf("Expected [-32002] error, got: %s", text)
		}
		if elapsed > 2*time.Second {
			t.Errorf("Expected an immediate failure, took %v", elapsed)
		}
	})
}

// TestGetConsoleLogsToolIntegration tests the get_console_logs tool with real browser instances.
func TestGetConsoleLogsToolIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())

	createHandler := SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true, nil)
	navigateHandler := NavigateHandler(mgr, DefaultTimeoutConfig(), nil, nil)
	evaluateHandler := EvaluateHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())
	consoleLogsHandler := GetConsoleLogsHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())
	ctx := context.Background()

	// Create a session
	createReq := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name:      "session_create",
			Arguments: map[string]any{},
		},
	}
	createResult, err := createHandler(ctx, createReq)
	if err != nil {
		t.Fatalf("Create handler returned error: %v", err)
	}
	if createResult.IsError {
		skipIfPlaywrightNotInstalled(t, extractErrorFromResult(createResult))
		t.Fatalf("Create failed: %s", extractTextContent(createResult.Content))
	}
	sessionID := strings.TrimPrefix(extractTextContent(createResult.Content), "Created session: ")
	defer mgr.CloseSession(ctx, sessionID)

	// Navigate to a test page
	navReq := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name: "navigate",
			Arguments: map[string]any{
				"sessionId": sessionID,
				"url":       "about:blank",
			},
		},
	}
	navigateHandler(ctx, navReq)

	// Generate console logs using evaluate
	evalReq := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name: "evaluate",
			Arguments: map[string]any{
				"sessionId":  sessionID,
				"expression": "console.log('test log'); console.warn('test warning'); console.error('test error'); true",
			},
		},
	}
	evaluateHandler(ctx, evalReq)

	t.Run("retrieves console logs", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "get_console_logs",
				Arguments: map[string]any{
					"sessionId": sessionID,
				},
			},
		}

		result, err := consoleLogsHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}

		text := extractTextContent(result.Content)
		var logs []session.ConsoleLogEntry
		if err := json.Unmarshal([]byte(text), &logs); err != nil {
			t.Fatalf("Failed to parse console logs: %v", err)
		}

		// Verify we captured logs
		if len(logs) < 3 {
			t.Errorf("Expected at least 3 log entries, got %d", len(logs))
		}
	})

	t.Run("filters by level", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "get_console_logs",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"level":     "error",
				},
			},
		}

		result, err := consoleLogsHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}

		text := extractTextContent(result.Content)
		var logs []session.ConsoleLogEntry
		if err := json.Unmarshal([]byte(text), &logs); err != nil {
			t.Fatalf("Failed to parse console logs: %v", err)
		}

		// All returned logs should be error level
		for _, log := range logs {
			if log.Level != session.ConsoleLogLevelError {
				t.Errorf("Expected error level, got %s", log.Level)
			}
		}
	})

	t.Run("long entries are cut", func(t *testing.T) {
		result, err := evaluateHandler(ctx, mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "evaluate",
				Arguments: map[string]any{
					"sessionId":  sessionID,
					"expression": "(() => { const s = 'x'.repeat(8*1024*1024); for (let i = 0; i < 100; i++) console.log(s); return 1; })()",
					"timeout":    float64(120000),
				},
			},
		})
		if err != nil || result.IsError {
			t.Fatalf("evaluate failed: %v %s", err, extractTextContent(result.Content))
		}

		sess, ok := mgr.GetSession(ctx, sessionID)
		if !ok {
			t.Fatal("session not found")
		}
		// Console events arrive after evaluate returns; wait for the last one.
		cutEntries := func() (cut, chars int) {
			for _, e := range sess.ConsoleLogs.Get(0, "") {
				chars += utf8.RuneCountInString(e.Text)
				if strings.HasSuffix(e.Text, "…") {
					cut++
				}
			}
			return cut, chars
		}
		deadline := time.Now().Add(60 * time.Second)
		cut, chars := cutEntries()
		for cut < session.DefaultConsoleLogBufferSize && time.Now().Before(deadline) {
			time.Sleep(100 * time.Millisecond)
			cut, chars = cutEntries()
		}
		if cut != session.DefaultConsoleLogBufferSize {
			t.Fatalf("buffer holds %d cut entries, want %d", cut, session.DefaultConsoleLogBufferSize)
		}
		if chars > 1000000 {
			t.Errorf("buffer holds %d characters of text, want at most 1000000", chars)
		}

		logsResult, err := consoleLogsHandler(ctx, mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name:      "get_console_logs",
				Arguments: map[string]any{"sessionId": sessionID},
			},
		})
		if err != nil || logsResult.IsError {
			t.Fatalf("get_console_logs failed: %v %s", err, extractTextContent(logsResult.Content))
		}
		var logs []session.ConsoleLogEntry
		if err := json.Unmarshal([]byte(extractTextContent(logsResult.Content)), &logs); err != nil {
			t.Fatalf("Failed to parse console logs: %v", err)
		}
		if len(logs) == 0 {
			t.Fatal("get_console_logs returned no entries")
		}
		for i, log := range logs {
			if !strings.HasSuffix(log.Text, "…") {
				t.Errorf("entry %d does not end with …", i)
			}
		}
	})
}

// TestClickToolIntegration tests the click tool with real browser instances.
func TestClickToolIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())

	createHandler := SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true, nil)
	navigateHandler := NavigateHandler(mgr, DefaultTimeoutConfig(), nil, nil)
	clickHandler := ClickHandler(mgr, DefaultTimeoutConfig(), nil)
	ctx := context.Background()

	// Create a session
	createReq := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name:      "session_create",
			Arguments: map[string]any{},
		},
	}
	createResult, err := createHandler(ctx, createReq)
	if err != nil {
		t.Fatalf("Create handler returned error: %v", err)
	}
	if createResult.IsError {
		skipIfPlaywrightNotInstalled(t, extractErrorFromResult(createResult))
		t.Fatalf("Create failed: %s", extractTextContent(createResult.Content))
	}
	sessionID := strings.TrimPrefix(extractTextContent(createResult.Content), "Created session: ")
	defer mgr.CloseSession(ctx, sessionID)

	// Navigate to a page with a clickable button
	testPage := `data:text/html,<html><body><button id="btn" onclick="this.textContent='clicked'">Click me</button></body></html>`
	navReq := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name: "navigate",
			Arguments: map[string]any{
				"sessionId": sessionID,
				"url":       testPage,
			},
		},
	}
	navResult, err := navigateHandler(ctx, navReq)
	if err != nil || navResult.IsError {
		t.Fatalf("Navigation failed: %v", extractTextContent(navResult.Content))
	}

	t.Run("clicks element successfully", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "click",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"selector":  "#btn",
				},
			},
		}

		result, err := clickHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}

		text := extractTextContent(result.Content)
		if !strings.Contains(text, "Clicked element") {
			t.Errorf("Expected click success message, got: %s", text)
		}
	})

	t.Run("returns error for non-existent element", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "click",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"selector":  "#non-existent",
					"timeout":   float64(1000),
				},
			},
		}

		result, err := clickHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if !result.IsError {
			t.Error("Expected error for non-existent element")
		}
	})

	t.Run("returns error for invalid session", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "click",
				Arguments: map[string]any{
					"sessionId": "sess-invalid",
					"selector":  "#btn",
				},
			},
		}

		result, err := clickHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if !result.IsError {
			t.Error("Expected error for invalid session")
		}

		text := extractTextContent(result.Content)
		if !strings.Contains(text, "[-32001]") {
			t.Errorf("Expected session not found error code, got: %s", text)
		}
	})

	sess, ok := mgr.GetSession(ctx, sessionID)
	if !ok {
		t.Fatal("session not found")
	}
	navigateTo := func(t *testing.T, body string) playwright.Page {
		t.Helper()
		result, err := navigateHandler(ctx, mcp.CallToolRequest{Params: mcp.CallToolParams{Name: "navigate", Arguments: map[string]any{
			"sessionId": sessionID,
			"url":       "data:text/html,<html><body style='margin:0'>" + body + allMouseEventRecorderJS + "</body></html>",
		}}})
		if err != nil || result.IsError {
			t.Fatalf("Navigation failed: %v", extractTextContent(result.Content))
		}
		return sess.ActivePage()
	}
	humanized := &ResponseConfig{HumanizeInput: true}

	t.Run("humanized approach", func(t *testing.T) {
		page := navigateTo(t, `<div style="height:1500px"></div><button id="low" style="width:200px;height:60px">Low</button>`)
		result, err := ClickHandler(mgr, DefaultTimeoutConfig(), humanized)(ctx, mcp.CallToolRequest{
			Params: mcp.CallToolParams{Name: "click", Arguments: map[string]any{"sessionId": sessionID, "selector": "#low"}},
		})
		if err != nil || result.IsError {
			t.Fatalf("humanized click failed: %v %s", err, extractTextContent(result.Content))
		}
		events := recordedEvents(t, page)
		moves, down := 0, recordedMouseEvent{}
		var last recordedMouseEvent
		for _, e := range events {
			if e.Type == "mousedown" {
				down = e
				break
			}
			if e.Type == "mousemove" {
				moves++
				last = e
			}
		}
		if down.Type == "" || moves < 5 {
			t.Fatalf("%d mousemove events before mousedown (%v), want at least 5 and a mousedown", moves, events)
		}
		if last.X != down.X || last.Y != down.Y {
			t.Errorf("last mousemove at (%v, %v), mousedown at (%v, %v); want the same point", last.X, last.Y, down.X, down.Y)
		}
		raw, err := page.Evaluate(`() => { const r = document.getElementById('low').getBoundingClientRect(); return [r.x, r.y, r.width, r.height]; }`)
		if err != nil {
			t.Fatal(err)
		}
		r, _ := raw.([]any)
		x, y, w, h := toFloat(r[0]), toFloat(r[1]), toFloat(r[2]), toFloat(r[3])
		if y < 0 || y+h > 720 {
			t.Errorf("button at y=%v, height %v, want it scrolled into view", y, h)
		}
		if down.X < x+w/4-1 || down.X > x+3*w/4+1 || down.Y < y+h/4-1 || down.Y > y+3*h/4+1 {
			t.Errorf("mousedown at (%v, %v), want inside the central half of the button at (%v, %v) %vx%v", down.X, down.Y, x, y, w, h)
		}
	})

	t.Run("default dispatch unchanged", func(t *testing.T) {
		page := navigateTo(t, `<button id="b" style="position:absolute;left:200px;top:150px;width:120px;height:40px">B</button>`)
		types := func() []string {
			var out []string
			for _, e := range recordedEvents(t, page) {
				out = append(out, e.Type)
			}
			return out
		}
		reset := func() {
			t.Helper()
			if err := page.Mouse().Move(0, 0); err != nil {
				t.Fatal(err)
			}
			if _, err := page.Evaluate("window.__ev = []"); err != nil {
				t.Fatal(err)
			}
		}
		for _, tc := range []struct {
			tool   string
			viaMCP func() *mcp.CallToolResult
			direct func() error
		}{
			{"click", func() *mcp.CallToolResult {
				r, _ := clickHandler(ctx, mcp.CallToolRequest{Params: mcp.CallToolParams{Name: "click", Arguments: map[string]any{"sessionId": sessionID, "selector": "#b"}}})
				return r
			}, func() error { return page.Locator("#b").Click() }},
			{"hover", func() *mcp.CallToolResult {
				r, _ := HoverHandler(mgr, DefaultTimeoutConfig(), nil)(ctx, mcp.CallToolRequest{Params: mcp.CallToolParams{Name: "hover", Arguments: map[string]any{"sessionId": sessionID, "selector": "#b"}}})
				return r
			}, func() error { return page.Locator("#b").Hover() }},
		} {
			reset()
			if result := tc.viaMCP(); result == nil || result.IsError {
				t.Fatalf("%s failed", tc.tool)
			}
			viaTool := types()
			reset()
			if err := tc.direct(); err != nil {
				t.Fatal(err)
			}
			direct := types()
			if strings.Join(viaTool, ",") != strings.Join(direct, ",") || len(viaTool) == 0 {
				t.Errorf("%s dispatched %v, locator.%s dispatched %v; want the same", tc.tool, viaTool, tc.tool, direct)
			}
		}
	})
}

// allMouseEventRecorderJS records every mouse and pointer event the document
// sees, with viewport coordinates, in window.__ev.
const allMouseEventRecorderJS = `<script>
window.__ev = [];
for (const type of ['mousemove', 'mousedown', 'mouseup', 'click', 'mouseover', 'mouseout', 'mouseenter', 'mouseleave',
	'pointermove', 'pointerdown', 'pointerup', 'pointerover', 'pointerout', 'pointerenter', 'pointerleave']) {
	document.addEventListener(type, (e) => window.__ev.push({type, x: e.clientX, y: e.clientY, t: performance.now()}), true);
}
</script>`

// recordedEvents returns the events page recorded in window.__ev.
func recordedEvents(t *testing.T, page playwright.Page) []recordedMouseEvent {
	t.Helper()
	v, err := page.Evaluate("window.__ev")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var events []recordedMouseEvent
	if err := json.Unmarshal(raw, &events); err != nil {
		t.Fatal(err)
	}
	return events
}

// TestInteractionErrorCodesIntegration checks that the element actions return
// the error codes their descriptions state, from Playwright's real call log:
// [-32003] for a selector that matches nothing before the timeout or an action
// that started and ran out of time, and [-32002] for an element that matched
// but cannot take the action.
func TestInteractionErrorCodesIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())

	createHandler := SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true, nil)
	navigateHandler := NavigateHandler(mgr, DefaultTimeoutConfig(), nil, nil)
	clickHandler := ClickHandler(mgr, DefaultTimeoutConfig(), nil)
	fillHandler := FillHandler(mgr, DefaultTimeoutConfig(), nil)
	typeHandler := TypeHandler(mgr, DefaultTimeoutConfig(), nil)
	humanizedClickHandler := ClickHandler(mgr, DefaultTimeoutConfig(), &ResponseConfig{HumanizeInput: true})
	ctx := context.Background()

	createResult, err := createHandler(ctx, mcp.CallToolRequest{
		Params: mcp.CallToolParams{Name: "session_create", Arguments: map[string]any{}},
	})
	if err != nil {
		t.Fatalf("Create handler returned error: %v", err)
	}
	if createResult.IsError {
		skipIfPlaywrightNotInstalled(t, extractErrorFromResult(createResult))
		t.Fatalf("Create failed: %s", extractTextContent(createResult.Content))
	}
	sessionID := strings.TrimPrefix(extractTextContent(createResult.Content), "Created session: ")
	defer mgr.CloseSession(ctx, sessionID)

	page := `<html><body>` +
		`<button id="off" disabled>Off</button>` +
		`<div style="position:relative"><button id="covered">Covered</button>` +
		`<div style="position:absolute;inset:0;background:gray"></div></div>` +
		`<button id="hidden" style="display:none">Hidden</button>` +
		`<input id="locked" disabled>` +
		`<input id="q">` +
		`</body></html>`
	navResult, err := navigateHandler(ctx, mcp.CallToolRequest{
		Params: mcp.CallToolParams{Name: "navigate", Arguments: map[string]any{
			"sessionId": sessionID,
			"url":       "data:text/html," + page,
		}},
	})
	if err != nil || navResult.IsError {
		t.Fatalf("Navigation failed: %v %s", err, extractTextContent(navResult.Content))
	}

	for _, tc := range []struct {
		name     string
		handler  server.ToolHandlerFunc
		tool     string
		args     map[string]any
		wantCode string
	}{
		{"missing element", clickHandler, "click", map[string]any{"selector": "#missing"}, "[-32003]"},
		{"disabled element", clickHandler, "click", map[string]any{"selector": "#off"}, "[-32002]"},
		{"covered element", clickHandler, "click", map[string]any{"selector": "#covered"}, "[-32002]"},
		{"covered element, humanized", humanizedClickHandler, "click", map[string]any{"selector": "#covered"}, "[-32002]"},
		{"hidden element", clickHandler, "click", map[string]any{"selector": "#hidden"}, "[-32002]"},
		{"fill on a disabled input", fillHandler, "fill", map[string]any{"selector": "#locked", "value": "x"}, "[-32002]"},
		// The typed text holds a not-actionable phrase, which Playwright echoes
		// into the call log; the action still started, so it is a timeout.
		{"slow type", typeHandler, "type", map[string]any{"selector": "#q", "text": "the element is not saved", "delay": float64(200)}, "[-32003]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := map[string]any{"sessionId": sessionID, "timeout": float64(500)}
			maps.Copy(args, tc.args)
			result, err := tc.handler(ctx, mcp.CallToolRequest{
				Params: mcp.CallToolParams{Name: tc.tool, Arguments: args},
			})
			if err != nil {
				t.Fatalf("Handler returned error: %v", err)
			}
			text := extractTextContent(result.Content)
			if !result.IsError || !strings.HasPrefix(text, tc.wantCode) {
				t.Errorf("%s with %v = %q, want an error starting with %s", tc.tool, tc.args, text, tc.wantCode)
			}
		})
	}
}

// TestTypeToolIntegration tests the type tool with real browser instances.
func TestTypeToolIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())

	createHandler := SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true, nil)
	navigateHandler := NavigateHandler(mgr, DefaultTimeoutConfig(), nil, nil)
	typeHandler := TypeHandler(mgr, DefaultTimeoutConfig(), nil)
	ctx := context.Background()

	// Create a session
	createReq := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name:      "session_create",
			Arguments: map[string]any{},
		},
	}
	createResult, err := createHandler(ctx, createReq)
	if err != nil {
		t.Fatalf("Create handler returned error: %v", err)
	}
	if createResult.IsError {
		skipIfPlaywrightNotInstalled(t, extractErrorFromResult(createResult))
		t.Fatalf("Create failed: %s", extractTextContent(createResult.Content))
	}
	sessionID := strings.TrimPrefix(extractTextContent(createResult.Content), "Created session: ")
	defer mgr.CloseSession(ctx, sessionID)

	// Navigate to a page with an input field
	testPage := `data:text/html,<html><body><input id="input" type="text" /></body></html>`
	navReq := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name: "navigate",
			Arguments: map[string]any{
				"sessionId": sessionID,
				"url":       testPage,
			},
		},
	}
	navResult, err := navigateHandler(ctx, navReq)
	if err != nil || navResult.IsError {
		t.Fatalf("Navigation failed: %v", extractTextContent(navResult.Content))
	}

	t.Run("types text into input", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "type",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"selector":  "#input",
					"text":      "Hello World",
				},
			},
		}

		result, err := typeHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}

		text := extractTextContent(result.Content)
		if !strings.Contains(text, "Typed text into element") {
			t.Errorf("Expected type success message, got: %s", text)
		}
	})

	t.Run("returns error for invalid session", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "type",
				Arguments: map[string]any{
					"sessionId": "sess-invalid",
					"selector":  "#input",
					"text":      "test",
				},
			},
		}

		result, err := typeHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if !result.IsError {
			t.Error("Expected error for invalid session")
		}
	})
}

// TestFillToolIntegration tests the fill tool with real browser instances.
func TestFillToolIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())

	createHandler := SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true, nil)
	navigateHandler := NavigateHandler(mgr, DefaultTimeoutConfig(), nil, nil)
	fillHandler := FillHandler(mgr, DefaultTimeoutConfig(), nil)
	ctx := context.Background()

	// Create a session
	createReq := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name:      "session_create",
			Arguments: map[string]any{},
		},
	}
	createResult, err := createHandler(ctx, createReq)
	if err != nil {
		t.Fatalf("Create handler returned error: %v", err)
	}
	if createResult.IsError {
		skipIfPlaywrightNotInstalled(t, extractErrorFromResult(createResult))
		t.Fatalf("Create failed: %s", extractTextContent(createResult.Content))
	}
	sessionID := strings.TrimPrefix(extractTextContent(createResult.Content), "Created session: ")
	defer mgr.CloseSession(ctx, sessionID)

	// Navigate to a page with an input field
	testPage := `data:text/html,<html><body><input id="input" type="text" value="existing" /></body></html>`
	navReq := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name: "navigate",
			Arguments: map[string]any{
				"sessionId": sessionID,
				"url":       testPage,
			},
		},
	}
	navResult, err := navigateHandler(ctx, navReq)
	if err != nil || navResult.IsError {
		t.Fatalf("Navigation failed: %v", extractTextContent(navResult.Content))
	}

	t.Run("fills input with text", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "fill",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"selector":  "#input",
					"value":     "New Value",
				},
			},
		}

		result, err := fillHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}

		text := extractTextContent(result.Content)
		if !strings.Contains(text, "Filled element") {
			t.Errorf("Expected fill success message, got: %s", text)
		}
	})

	t.Run("returns error for invalid session", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "fill",
				Arguments: map[string]any{
					"sessionId": "sess-invalid",
					"selector":  "#input",
					"value":     "test",
				},
			},
		}

		result, err := fillHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if !result.IsError {
			t.Error("Expected error for invalid session")
		}
	})

	// keyEvent is one key event the fixture recorded.
	type keyEvent struct {
		Type string  `json:"type"`
		Key  string  `json:"key"`
		T    float64 `json:"t"`
	}
	keyPage := `data:text/html,<html><body><input id="h" value="old"><script>
		window.__keys = [];
		for (const type of ['keydown', 'keyup']) document.addEventListener(type, (e) => window.__keys.push({type, key: e.key, t: performance.now()}), true);
		</script></body></html>`
	fillWith := func(t *testing.T, handler server.ToolHandlerFunc, args map[string]any) (playwright.Page, []keyEvent, time.Duration) {
		t.Helper()
		navResult, err := navigateHandler(ctx, mcp.CallToolRequest{Params: mcp.CallToolParams{Name: "navigate", Arguments: map[string]any{
			"sessionId": sessionID, "url": keyPage,
		}}})
		if err != nil || navResult.IsError {
			t.Fatalf("Navigation failed: %v", extractTextContent(navResult.Content))
		}
		full := map[string]any{"sessionId": sessionID, "selector": "#h"}
		maps.Copy(full, args)
		start := time.Now()
		result, err := handler(ctx, mcp.CallToolRequest{Params: mcp.CallToolParams{Name: "fill", Arguments: full}})
		elapsed := time.Since(start)
		if err != nil || result.IsError {
			t.Fatalf("fill failed: %v %s", err, extractTextContent(result.Content))
		}
		sess, _ := mgr.GetSession(ctx, sessionID)
		page := sess.ActivePage()
		v, err := page.Evaluate("window.__keys")
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(v)
		var keys []keyEvent
		if err := json.Unmarshal(raw, &keys); err != nil {
			t.Fatal(err)
		}
		return page, keys, elapsed
	}
	inputValue := func(t *testing.T, page playwright.Page) string {
		t.Helper()
		v, err := page.Locator("#h").InputValue()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	humanizedFill := FillHandler(mgr, DefaultTimeoutConfig(), &ResponseConfig{HumanizeInput: true})

	t.Run("humanized keys", func(t *testing.T) {
		page, keys, _ := fillWith(t, humanizedFill, map[string]any{"value": "hello"})
		if got := inputValue(t, page); got != "hello" {
			t.Errorf("value = %q, want hello", got)
		}
		// Clearing the field with locator.Fill("") presses Delete once,
		// as Playwright clears a text field; the typed value is the five
		// keys after it.
		var downs []float64
		ups, clears := 0, 0
		for _, k := range keys {
			switch {
			case k.Key == "Delete":
				clears++
			case k.Type == "keydown":
				downs = append(downs, k.T)
			case k.Type == "keyup":
				ups++
			}
		}
		if len(downs) != 5 || ups != 5 || clears > 2 {
			t.Fatalf("%d keydown and %d keyup events for the value and %d for the clear (%v), want 5, 5, and at most 2", len(downs), ups, clears, keys)
		}
		for i := 1; i < len(downs); i++ {
			if gap := downs[i] - downs[i-1]; gap < 30 {
				t.Errorf("keydown %d came %.1fms after the previous one, want at least 30ms", i, gap)
			}
		}
	})

	t.Run("pauses shrink to the deadline", func(t *testing.T) {
		value := strings.Repeat("abcdefghij", 20)
		page, _, elapsed := fillWith(t, humanizedFill, map[string]any{"value": value, "timeout": float64(3000)})
		t.Logf("fill of %d characters took %v", len(value), elapsed)
		if elapsed >= 3*time.Second {
			t.Errorf("fill took %v, over its 3000ms timeout", elapsed)
		}
		if got := inputValue(t, page); got != value {
			t.Errorf("value has %d characters, want all %d", len(got), len(value))
		}
	})

	t.Run("humanized fill sets the inputs Playwright sets", func(t *testing.T) {
		for _, tc := range []struct{ html, value, want string }{
			{`<input id="h" type="date">`, "2024-01-15", "2024-01-15"},
			{`<input id="h" type="range" min="0" max="100">`, "30", "30"},
			{`<input id="h" type="color">`, "#ff0000", "#ff0000"},
			{`<form onsubmit="window.__submitted = true; return false"><input id="h"></form>`, "two\nlines", "two lines"}, // as Playwright's own fill leaves it in Chromium
		} {
			navResult, err := navigateHandler(ctx, mcp.CallToolRequest{Params: mcp.CallToolParams{Name: "navigate", Arguments: map[string]any{
				"sessionId": sessionID, "url": "data:text/html,<html><body>" + tc.html + "</body></html>",
			}}})
			if err != nil || navResult.IsError {
				t.Fatalf("Navigation failed: %v", extractTextContent(navResult.Content))
			}
			result, err := humanizedFill(ctx, mcp.CallToolRequest{Params: mcp.CallToolParams{Name: "fill", Arguments: map[string]any{
				"sessionId": sessionID, "selector": "#h", "value": tc.value,
			}}})
			if err != nil || result.IsError {
				t.Fatalf("fill of %s failed: %v %s", tc.html, err, extractTextContent(result.Content))
			}
			sess, _ := mgr.GetSession(ctx, sessionID)
			page := sess.ActivePage()
			if got := inputValue(t, page); got != tc.want {
				t.Errorf("%s value = %q, want %q", tc.html, got, tc.want)
			}
			if submitted, _ := page.Evaluate("window.__submitted === true"); submitted == true {
				t.Errorf("%s: the form was submitted", tc.html)
			}
		}
	})

	t.Run("humanized fill types one line break per CRLF", func(t *testing.T) {
		navResult, err := navigateHandler(ctx, mcp.CallToolRequest{Params: mcp.CallToolParams{Name: "navigate", Arguments: map[string]any{
			"sessionId": sessionID, "url": "data:text/html,<html><body><textarea id=\"h\"></textarea></body></html>",
		}}})
		if err != nil || navResult.IsError {
			t.Fatalf("Navigation failed: %v", extractTextContent(navResult.Content))
		}
		result, err := humanizedFill(ctx, mcp.CallToolRequest{Params: mcp.CallToolParams{Name: "fill", Arguments: map[string]any{
			"sessionId": sessionID, "selector": "#h", "value": "a\r\nb",
		}}})
		if err != nil || result.IsError {
			t.Fatalf("fill failed: %v %s", err, extractTextContent(result.Content))
		}
		sess, _ := mgr.GetSession(ctx, sessionID)
		if got := inputValue(t, sess.ActivePage()); got != "a\nb" {
			t.Errorf("value = %q, want one line break", got)
		}
	})

	t.Run("default fill unchanged", func(t *testing.T) {
		page, keys, _ := fillWith(t, fillHandler, map[string]any{"value": "hello"})
		if got := inputValue(t, page); got != "hello" {
			t.Errorf("value = %q, want hello", got)
		}
		for _, k := range keys {
			if k.Type == "keydown" {
				t.Fatalf("default fill fired %v", keys)
			}
		}
	})
}

// TestSelectOptionToolIntegration tests the select_option tool with real browser instances.
func TestSelectOptionToolIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())

	createHandler := SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true, nil)
	navigateHandler := NavigateHandler(mgr, DefaultTimeoutConfig(), nil, nil)
	selectHandler := SelectOptionHandler(mgr, DefaultTimeoutConfig(), nil)
	ctx := context.Background()

	// Create a session
	createReq := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name:      "session_create",
			Arguments: map[string]any{},
		},
	}
	createResult, err := createHandler(ctx, createReq)
	if err != nil {
		t.Fatalf("Create handler returned error: %v", err)
	}
	if createResult.IsError {
		skipIfPlaywrightNotInstalled(t, extractErrorFromResult(createResult))
		t.Fatalf("Create failed: %s", extractTextContent(createResult.Content))
	}
	sessionID := strings.TrimPrefix(extractTextContent(createResult.Content), "Created session: ")
	defer mgr.CloseSession(ctx, sessionID)

	// Navigate to a page with a select dropdown
	testPage := `data:text/html,<html><body><select id="select"><option value="a">Option A</option><option value="b">Option B</option><option value="c">Option C</option></select></body></html>`
	navReq := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name: "navigate",
			Arguments: map[string]any{
				"sessionId": sessionID,
				"url":       testPage,
			},
		},
	}
	navResult, err := navigateHandler(ctx, navReq)
	if err != nil || navResult.IsError {
		t.Fatalf("Navigation failed: %v", extractTextContent(navResult.Content))
	}

	t.Run("selects option by value", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "select_option",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"selector":  "#select",
					"value":     "b",
				},
			},
		}

		result, err := selectHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}

		text := extractTextContent(result.Content)
		if !strings.Contains(text, "Selected option") {
			t.Errorf("Expected select success message, got: %s", text)
		}
	})

	t.Run("returns error for invalid session", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "select_option",
				Arguments: map[string]any{
					"sessionId": "sess-invalid",
					"selector":  "#select",
					"value":     "a",
				},
			},
		}

		result, err := selectHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if !result.IsError {
			t.Error("Expected error for invalid session")
		}
	})
}

// TestHoverToolIntegration tests the hover tool with real browser instances.
func TestHoverToolIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())

	createHandler := SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true, nil)
	navigateHandler := NavigateHandler(mgr, DefaultTimeoutConfig(), nil, nil)
	hoverHandler := HoverHandler(mgr, DefaultTimeoutConfig(), nil)
	ctx := context.Background()

	// Create a session
	createReq := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name:      "session_create",
			Arguments: map[string]any{},
		},
	}
	createResult, err := createHandler(ctx, createReq)
	if err != nil {
		t.Fatalf("Create handler returned error: %v", err)
	}
	if createResult.IsError {
		skipIfPlaywrightNotInstalled(t, extractErrorFromResult(createResult))
		t.Fatalf("Create failed: %s", extractTextContent(createResult.Content))
	}
	sessionID := strings.TrimPrefix(extractTextContent(createResult.Content), "Created session: ")
	defer mgr.CloseSession(ctx, sessionID)

	// Navigate to a page with a hoverable element
	testPage := `data:text/html,<html><body><div id="hover-target" style="width:100px;height:100px;background:blue;">Hover me</div></body></html>`
	navReq := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name: "navigate",
			Arguments: map[string]any{
				"sessionId": sessionID,
				"url":       testPage,
			},
		},
	}
	navResult, err := navigateHandler(ctx, navReq)
	if err != nil || navResult.IsError {
		t.Fatalf("Navigation failed: %v", extractTextContent(navResult.Content))
	}

	t.Run("hovers over element successfully", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "hover",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"selector":  "#hover-target",
				},
			},
		}

		result, err := hoverHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}

		text := extractTextContent(result.Content)
		if !strings.Contains(text, "Hovered over element") {
			t.Errorf("Expected hover success message, got: %s", text)
		}
	})

	t.Run("returns error for invalid session", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "hover",
				Arguments: map[string]any{
					"sessionId": "sess-invalid",
					"selector":  "#hover-target",
				},
			},
		}

		result, err := hoverHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if !result.IsError {
			t.Error("Expected error for invalid session")
		}
	})
}

// TestPressKeyToolIntegration tests the press_key tool with real browser instances.
func TestPressKeyToolIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())

	createHandler := SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true, nil)
	navigateHandler := NavigateHandler(mgr, DefaultTimeoutConfig(), nil, nil)
	pressKeyHandler := PressKeyHandler(mgr, DefaultTimeoutConfig(), nil)
	ctx := context.Background()

	// Create a session
	createReq := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name:      "session_create",
			Arguments: map[string]any{},
		},
	}
	createResult, err := createHandler(ctx, createReq)
	if err != nil {
		t.Fatalf("Create handler returned error: %v", err)
	}
	if createResult.IsError {
		skipIfPlaywrightNotInstalled(t, extractErrorFromResult(createResult))
		t.Fatalf("Create failed: %s", extractTextContent(createResult.Content))
	}
	sessionID := strings.TrimPrefix(extractTextContent(createResult.Content), "Created session: ")
	defer mgr.CloseSession(ctx, sessionID)

	// Navigate to a page with a text area
	testPage := `data:text/html,<html><body><textarea id="textarea"></textarea></body></html>`
	navReq := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name: "navigate",
			Arguments: map[string]any{
				"sessionId": sessionID,
				"url":       testPage,
			},
		},
	}
	navResult, err := navigateHandler(ctx, navReq)
	if err != nil || navResult.IsError {
		t.Fatalf("Navigation failed: %v", extractTextContent(navResult.Content))
	}

	t.Run("presses key successfully", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "press_key",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"key":       "Tab",
				},
			},
		}

		result, err := pressKeyHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}

		text := extractTextContent(result.Content)
		if !strings.Contains(text, "Pressed key") {
			t.Errorf("Expected press key success message, got: %s", text)
		}
	})

	t.Run("presses key with modifiers", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "press_key",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"key":       "a",
					"modifiers": []any{"Control"},
				},
			},
		}

		result, err := pressKeyHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}

		text := extractTextContent(result.Content)
		if !strings.Contains(text, "Pressed key") {
			t.Errorf("Expected press key success message, got: %s", text)
		}
	})

	t.Run("returns error for invalid session", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "press_key",
				Arguments: map[string]any{
					"sessionId": "sess-invalid",
					"key":       "Enter",
				},
			},
		}

		result, err := pressKeyHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if !result.IsError {
			t.Error("Expected error for invalid session")
		}
	})
}

// TestGetNetworkLogsToolIntegration tests the get_network_logs tool with real browser instances.
func TestGetNetworkLogsToolIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())

	createHandler := SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true, nil)
	navigateHandler := NavigateHandler(mgr, DefaultTimeoutConfig(), nil, nil)
	networkLogsHandler := GetNetworkLogsHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())
	closeHandler := SessionCloseHandler(mgr, DefaultTimeoutConfig())
	ctx := context.Background()

	// Create a session
	createReq := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name:      "session_create",
			Arguments: map[string]any{},
		},
	}
	createResult, err := createHandler(ctx, createReq)
	if err != nil {
		t.Fatalf("Create handler returned error: %v", err)
	}
	if createResult.IsError {
		skipIfPlaywrightNotInstalled(t, extractErrorFromResult(createResult))
		t.Fatalf("Create failed: %s", extractTextContent(createResult.Content))
	}
	sessionID := strings.TrimPrefix(extractTextContent(createResult.Content), "Created session: ")
	defer mgr.CloseSession(ctx, sessionID)

	t.Run("retrieves network logs after navigation", func(t *testing.T) {
		// Navigate to a data URL - this should generate at least one network request
		navReq := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "navigate",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"url":       "data:text/html,<html><body><h1>Test Page</h1></body></html>",
				},
			},
		}
		navResult, err := navigateHandler(ctx, navReq)
		if err != nil || navResult.IsError {
			t.Fatalf("Navigation failed: %v", extractTextContent(navResult.Content))
		}

		// Get network logs
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "get_network_logs",
				Arguments: map[string]any{
					"sessionId": sessionID,
				},
			},
		}

		result, err := networkLogsHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}

		text := extractTextContent(result.Content)
		var logs []networkLogOutput
		if err := json.Unmarshal([]byte(text), &logs); err != nil {
			t.Fatalf("Failed to parse network logs: %v", err)
		}

		// Data URLs may or may not generate network entries depending on the browser,
		// but the response should be valid JSON array
		_ = logs
	})

	t.Run("retrieves network logs after multiple navigations", func(t *testing.T) {
		// Navigate to first page
		navReq1 := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "navigate",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"url":       "data:text/html,<html><body><h1>Page 1</h1></body></html>",
				},
			},
		}
		navigateHandler(ctx, navReq1)

		// Navigate to second page
		navReq2 := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "navigate",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"url":       "data:text/html,<html><body><h1>Page 2</h1></body></html>",
				},
			},
		}
		navigateHandler(ctx, navReq2)

		// Get network logs
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "get_network_logs",
				Arguments: map[string]any{
					"sessionId": sessionID,
				},
			},
		}

		result, err := networkLogsHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}

		text := extractTextContent(result.Content)
		var logs []networkLogOutput
		if err := json.Unmarshal([]byte(text), &logs); err != nil {
			t.Fatalf("Failed to parse network logs: %v", err)
		}

		// Response should be valid JSON array
		_ = logs
	})

	t.Run("respects limit parameter", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "get_network_logs",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"limit":     float64(1),
				},
			},
		}

		result, err := networkLogsHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}

		text := extractTextContent(result.Content)
		var logs []networkLogOutput
		if err := json.Unmarshal([]byte(text), &logs); err != nil {
			t.Fatalf("Failed to parse network logs: %v", err)
		}

		if len(logs) > 1 {
			t.Errorf("Expected at most 1 entry with limit=1, got %d", len(logs))
		}
	})

	t.Run("filters by URL pattern", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "get_network_logs",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"filter": map[string]any{
						"urlPattern": "data:",
					},
				},
			},
		}

		result, err := networkLogsHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}

		text := extractTextContent(result.Content)
		var logs []networkLogOutput
		if err := json.Unmarshal([]byte(text), &logs); err != nil {
			t.Fatalf("Failed to parse network logs: %v", err)
		}

		// All returned entries should match the URL pattern
		for _, log := range logs {
			if !strings.Contains(log.URL, "data:") {
				t.Errorf("URL pattern filter failed: %s doesn't match 'data:'", log.URL)
			}
		}
	})

	t.Run("filters by status code", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "get_network_logs",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"filter": map[string]any{
						"statusMin": float64(200),
						"statusMax": float64(299),
					},
				},
			},
		}

		result, err := networkLogsHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}

		text := extractTextContent(result.Content)
		var logs []networkLogOutput
		if err := json.Unmarshal([]byte(text), &logs); err != nil {
			t.Fatalf("Failed to parse network logs: %v", err)
		}

		// All returned entries should have 2xx status
		for _, log := range logs {
			if log.Status < 200 || log.Status > 299 {
				t.Errorf("Status filter failed: status %d not in range 200-299", log.Status)
			}
		}
	})

	t.Run("returns error for invalid regex pattern", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "get_network_logs",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"filter": map[string]any{
						"urlPattern": "[invalid(",
					},
				},
			},
		}

		result, err := networkLogsHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if !result.IsError {
			t.Error("Expected error for invalid regex pattern")
		}

		text := extractTextContent(result.Content)
		if !strings.Contains(text, "invalid") && !strings.Contains(text, "regex") {
			t.Errorf("Expected invalid regex error message, got: %s", text)
		}
	})

	t.Run("returns error for non-existent session", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "get_network_logs",
				Arguments: map[string]any{
					"sessionId": "sess-non-existent",
				},
			},
		}

		result, err := networkLogsHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if !result.IsError {
			t.Error("Expected error for non-existent session")
		}

		text := extractTextContent(result.Content)
		if !strings.Contains(text, "[-32001]") {
			t.Errorf("Expected session not found error code, got: %s", text)
		}
	})

	t.Run("returns error after session is closed", func(t *testing.T) {
		// Create a new session specifically for this test
		createReq2 := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name:      "session_create",
				Arguments: map[string]any{},
			},
		}
		createResult2, err := createHandler(ctx, createReq2)
		if err != nil || createResult2.IsError {
			t.Fatalf("Create second session failed")
		}
		sessionID2 := strings.TrimPrefix(extractTextContent(createResult2.Content), "Created session: ")

		// Close the session
		closeReq := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "session_close",
				Arguments: map[string]any{
					"sessionId": sessionID2,
				},
			},
		}
		closeResult, err := closeHandler(ctx, closeReq)
		if err != nil || closeResult.IsError {
			t.Fatalf("Close session failed")
		}

		// Try to get network logs from closed session
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "get_network_logs",
				Arguments: map[string]any{
					"sessionId": sessionID2,
				},
			},
		}

		result, err := networkLogsHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if !result.IsError {
			t.Error("Expected error for closed session")
		}

		text := extractTextContent(result.Content)
		if !strings.Contains(text, "[-32001]") && !strings.Contains(text, "not found") {
			t.Errorf("Expected session not found error, got: %s", text)
		}
	})
}

// TestGetNetworkLogsWithRealNetworkTrafficIntegration tests network logging with actual HTTP requests.
func TestGetNetworkLogsWithRealNetworkTrafficIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())

	createHandler := SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true, nil)
	navigateHandler := NavigateHandler(mgr, DefaultTimeoutConfig(), nil, nil)
	networkLogsHandler := GetNetworkLogsHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())
	ctx := context.Background()

	// Create a session
	createReq := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name:      "session_create",
			Arguments: map[string]any{},
		},
	}
	createResult, err := createHandler(ctx, createReq)
	if err != nil {
		t.Fatalf("Create handler returned error: %v", err)
	}
	if createResult.IsError {
		skipIfPlaywrightNotInstalled(t, extractErrorFromResult(createResult))
		t.Fatalf("Create failed: %s", extractTextContent(createResult.Content))
	}
	sessionID := strings.TrimPrefix(extractTextContent(createResult.Content), "Created session: ")
	defer mgr.CloseSession(ctx, sessionID)

	t.Run("captures network requests from page with inline script", func(t *testing.T) {
		// Navigate to a page that makes a fetch request (will fail but still captured)
		testPage := `data:text/html,<html><body><script>
			fetch('https://example.com/api/test').catch(() => {});
		</script></body></html>`

		navReq := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "navigate",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"url":       testPage,
					"waitUntil": "networkidle",
				},
			},
		}
		navResult, err := navigateHandler(ctx, navReq)
		if err != nil {
			t.Fatalf("navigate failed: %v", err)
		}
		if navResult.IsError {
			t.Fatalf("navigate returned error: %v", extractTextContent(navResult.Content))
		}

		// Get network logs
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "get_network_logs",
				Arguments: map[string]any{
					"sessionId": sessionID,
				},
			},
		}

		result, err := networkLogsHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}

		text := extractTextContent(result.Content)
		var logs []networkLogOutput
		if err := json.Unmarshal([]byte(text), &logs); err != nil {
			t.Fatalf("Failed to parse network logs: %v", err)
		}

		_ = logs
	})

	t.Run("verifies network log entry format", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "get_network_logs",
				Arguments: map[string]any{
					"sessionId": sessionID,
				},
			},
		}

		result, err := networkLogsHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}

		text := extractTextContent(result.Content)
		var logs []networkLogOutput
		if err := json.Unmarshal([]byte(text), &logs); err != nil {
			t.Fatalf("Failed to parse network logs: %v", err)
		}

		// If there are entries, verify their format
		for _, log := range logs {
			// Timestamp should be in ISO 8601 format
			if log.Timestamp == "" {
				t.Error("Expected non-empty timestamp")
			}
			// Method should be a valid HTTP method
			if log.Method == "" {
				t.Error("Expected non-empty method")
			}
			// URL should be non-empty
			if log.URL == "" {
				t.Error("Expected non-empty URL")
			}
			// DurationMs should be non-negative
			if log.DurationMs < 0 {
				t.Errorf("Expected non-negative duration, got %d", log.DurationMs)
			}
		}
	})
}

// TestTimeoutBehaviorIntegration tests timeout handling across tool operations.
func TestTimeoutBehaviorIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())

	ctx := context.Background()

	// Create a session for timeout tests
	createHandler := SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true, nil)
	createReq := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name:      "session_create",
			Arguments: map[string]any{},
		},
	}
	createResult, err := createHandler(ctx, createReq)
	if err != nil {
		t.Fatalf("Create handler returned error: %v", err)
	}
	if createResult.IsError {
		skipIfPlaywrightNotInstalled(t, extractErrorFromResult(createResult))
		t.Fatalf("Create failed: %s", extractTextContent(createResult.Content))
	}
	sessionID := strings.TrimPrefix(extractTextContent(createResult.Content), "Created session: ")
	defer mgr.CloseSession(ctx, sessionID)

	// Navigate to a page with content for element tests
	defaultNavHandler := NavigateHandler(mgr, DefaultTimeoutConfig(), nil, nil)
	navReq := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name: "navigate",
			Arguments: map[string]any{
				"sessionId": sessionID,
				"url":       "data:text/html,<html><body><h1 id='title'>Hello</h1><input id='input' type='text'/></body></html>",
			},
		},
	}
	navResult, err := defaultNavHandler(ctx, navReq)
	if err != nil {
		t.Fatalf("Navigate handler returned error: %v", err)
	}
	if navResult.IsError {
		t.Fatalf("Navigate failed: %s", extractTextContent(navResult.Content))
	}

	t.Run("element timeout with non-existent element", func(t *testing.T) {
		// Use a very short timeout to trigger timeout quickly
		shortTimeoutConfig := &TimeoutConfig{
			Default:    500 * time.Millisecond,
			Navigation: 500 * time.Millisecond,
			Element:    500 * time.Millisecond,
			Script:     500 * time.Millisecond,
		}
		clickHandler := ClickHandler(mgr, shortTimeoutConfig, nil)

		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "click",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"selector":  "#does-not-exist",
					"timeout":   float64(500),
				},
			},
		}

		start := time.Now()
		result, err := clickHandler(ctx, req)
		elapsed := time.Since(start)

		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		// Should return an error (element not found or timeout)
		if !result.IsError {
			t.Fatal("Expected error for non-existent element with short timeout")
		}

		text := extractTextContent(result.Content)
		// Should contain either a timeout or element-not-found error code
		if !strings.Contains(text, "[-32002]") && !strings.Contains(text, "[-32003]") {
			t.Errorf("Expected element not found (-32002) or timeout (-32003) error, got: %s", text)
		}

		// The operation should complete within a reasonable time (not hang)
		if elapsed > 10*time.Second {
			t.Errorf("Operation took too long: %v (expected < 10s)", elapsed)
		}
	})

	t.Run("tool-level timeout parameter overrides config default", func(t *testing.T) {
		// Use a long default config, but override with short tool-level timeout
		longTimeoutConfig := &TimeoutConfig{
			Default:    60 * time.Second,
			Navigation: 60 * time.Second,
			Element:    60 * time.Second,
			Script:     60 * time.Second,
		}
		clickHandler := ClickHandler(mgr, longTimeoutConfig, nil)

		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "click",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"selector":  "#does-not-exist",
					"timeout":   float64(500), // 500ms override
				},
			},
		}

		start := time.Now()
		result, err := clickHandler(ctx, req)
		elapsed := time.Since(start)

		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		if !result.IsError {
			t.Fatal("Expected error for non-existent element")
		}

		// Should complete within a few seconds despite the 60s config default,
		// because the tool-level 500ms timeout overrides it
		if elapsed > 10*time.Second {
			t.Errorf("Tool-level timeout override not working: took %v (expected < 10s)", elapsed)
		}
	})

	t.Run("context cancellation propagates through tool operation", func(t *testing.T) {
		clickHandler := ClickHandler(mgr, DefaultTimeoutConfig(), nil)

		// Create a context that will be cancelled shortly
		cancelCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		defer cancel()

		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "click",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"selector":  "#does-not-exist",
				},
			},
		}

		start := time.Now()
		result, err := clickHandler(cancelCtx, req)
		elapsed := time.Since(start)

		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		// Should return an error (either timeout from context or element not found)
		if !result.IsError {
			t.Fatal("Expected error when context is cancelled")
		}

		// Should complete relatively quickly due to context cancellation
		if elapsed > 10*time.Second {
			t.Errorf("Context cancellation not propagating: took %v (expected < 10s)", elapsed)
		}
	})

	t.Run("script timeout with long-running JavaScript", func(t *testing.T) {
		// Use a very short script timeout
		shortScriptConfig := &TimeoutConfig{
			Default:    30 * time.Second,
			Navigation: 30 * time.Second,
			Element:    5 * time.Second,
			Script:     1 * time.Second,
		}
		evalHandler := EvaluateHandler(mgr, shortScriptConfig, DefaultResponseConfig())

		// JavaScript that runs for a long time (Promise that resolves after 30s)
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "evaluate",
				Arguments: map[string]any{
					"sessionId":  sessionID,
					"expression": "new Promise(resolve => setTimeout(resolve, 30000))",
				},
			},
		}

		start := time.Now()
		result, err := evalHandler(ctx, req)
		elapsed := time.Since(start)

		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		// Should return an error (timeout)
		if !result.IsError {
			t.Fatal("Expected error for long-running script with short timeout")
		}

		// Should complete within a reasonable time (context timeout of 1s + buffer)
		if elapsed > 15*time.Second {
			t.Errorf("Script timeout not working: took %v (expected < 15s)", elapsed)
		}
	})

	t.Run("navigation timeout with unreachable host", func(t *testing.T) {
		shortNavConfig := &TimeoutConfig{
			Default:    30 * time.Second,
			Navigation: 2 * time.Second,
			Element:    5 * time.Second,
			Script:     30 * time.Second,
		}
		navHandler := NavigateHandler(mgr, shortNavConfig, nil, nil)

		// Use a non-routable IP address that will timeout
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "navigate",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"url":       "http://192.0.2.1/timeout-test",
					"timeout":   float64(2000),
				},
			},
		}

		start := time.Now()
		result, err := navHandler(ctx, req)
		elapsed := time.Since(start)

		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}

		// Should return an error
		if !result.IsError {
			t.Fatal("Expected error for unreachable URL with short timeout")
		}

		text := extractTextContent(result.Content)
		// Should contain a timeout or navigation error
		if !strings.Contains(text, "[-32003]") && !strings.Contains(text, "[-32004]") {
			t.Errorf("Expected timeout (-32003) or navigation failed (-32004) error, got: %s", text)
		}

		// Should not hang - should complete within reasonable time
		if elapsed > 30*time.Second {
			t.Errorf("Navigation timeout not working: took %v (expected < 30s)", elapsed)
		}
	})
}

// TestAccessibilityTreeSemanticRolesIntegration exercises accessibilityTreeJS
// with diverse HTML structures to verify semantic role mapping, ARIA attribute
// extraction, heading levels, form controls, and hidden element exclusion.
// snapshotAttrsRe matches the bracketed attributes after a snapshot line's name,
// ending with its ref: e<n> on the first document, f<k>e<n> after.
const snapshotAttrsRe = `(?: \[[^\]]+\])* \[ref=(?:f\d+)?e\d+\](?: \[[^\]]+\])*`

func TestAccessibilityTreeSemanticRolesIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())

	createHandler := SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true, nil)
	navigateHandler := NavigateHandler(mgr, DefaultTimeoutConfig(), nil, nil)
	accessibilityHandler := GetAccessibilityTreeHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())
	ctx := context.Background()
	ts := startTestHTTPServer(t)

	// Create a session
	createReq := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name:      "session_create",
			Arguments: map[string]any{},
		},
	}
	createResult, err := createHandler(ctx, createReq)
	if err != nil {
		t.Fatalf("Create handler returned error: %v", err)
	}
	if createResult.IsError {
		skipIfPlaywrightNotInstalled(t, extractErrorFromResult(createResult))
		t.Fatalf("Create failed: %s", extractTextContent(createResult.Content))
	}
	sessionID := strings.TrimPrefix(extractTextContent(createResult.Content), "Created session: ")
	defer mgr.CloseSession(ctx, sessionID)

	navigate := func(t *testing.T, url string) {
		t.Helper()
		navReq := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "navigate",
				Arguments: map[string]any{
					"sessionId": sessionID,
					"url":       url,
				},
			},
		}
		if result, err := navigateHandler(ctx, navReq); err != nil || result.IsError {
			t.Fatalf("Navigation failed: %v %s", err, extractTextContent(result.Content))
		}
	}

	getTree := func(t *testing.T) string {
		t.Helper()
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "get_accessibility_tree",
				Arguments: map[string]any{
					"sessionId": sessionID,
				},
			},
		}
		result, err := accessibilityHandler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}
		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}
		return extractTextContent(result.Content)
	}

	// navigateAndGetTree navigates to a URL and returns the YAML snapshot.
	navigateAndGetTree := func(t *testing.T, url string) string {
		t.Helper()
		navigate(t, url)
		return getTree(t)
	}

	activePage := func(t *testing.T) playwright.Page {
		t.Helper()
		sess, ok := mgr.GetSession(ctx, sessionID)
		if !ok || sess.ActivePage() == nil {
			t.Fatal("Expected an active page")
		}
		return sess.ActivePage()
	}

	t.Run("semantic HTML roles", func(t *testing.T) {
		text := navigateAndGetTree(t, ts.URL+"/a11y-semantic")

		for _, role := range []string{"navigation", "main", "heading", "link", "article", "complementary", "contentinfo"} {
			if !strings.Contains(text, "- "+role) {
				t.Errorf("Expected role '%s' in snapshot:\n%s", role, text)
			}
		}
		for _, want := range []string{`navigation "Main Navigation"`, `link "Home"`, `heading "Page Title"`} {
			if !strings.Contains(text, want) {
				t.Errorf("Expected %s in snapshot:\n%s", want, text)
			}
		}
	})

	t.Run("form controls show values and states", func(t *testing.T) {
		navigate(t, ts.URL+"/a11y-forms")
		page := activePage(t)
		if err := page.Locator("#name").Fill("Ada Lovelace"); err != nil {
			t.Fatalf("fill failed: %v", err)
		}
		if err := page.Locator("#agree").Check(); err != nil {
			t.Fatalf("check failed: %v", err)
		}
		text := getTree(t)

		for _, role := range []string{"textbox", "checkbox", "combobox", "button"} {
			if !strings.Contains(text, "- "+role) {
				t.Errorf("Expected role '%s' in snapshot:\n%s", role, text)
			}
		}
		if !regexp.MustCompile(`textbox "Name"` + snapshotAttrsRe + `: Ada Lovelace`).MatchString(text) {
			t.Errorf("Expected the filled textbox to show its value:\n%s", text)
		}
		if !regexp.MustCompile(`checkbox "I agree to terms" \[checked\]`).MatchString(text) {
			t.Errorf("Expected the checked checkbox to show [checked]:\n%s", text)
		}
		if !strings.Contains(text, `combobox "Select role"`) {
			t.Errorf("Expected aria-label 'Select role':\n%s", text)
		}
		if !regexp.MustCompile(`button "Submit" \[expanded=false\]|button "Submit"`).MatchString(text) {
			t.Errorf("Expected the submit button:\n%s", text)
		}
	})

	t.Run("password redaction", func(t *testing.T) {
		navigate(t, ts.URL+"/a11y-password")
		page := activePage(t)
		const secret = "hunter2: correct horse"
		if err := page.Locator("#user").Fill("ada"); err != nil {
			t.Fatalf("fill failed: %v", err)
		}
		if err := page.Locator("#pass").Fill(secret); err != nil {
			t.Fatalf("fill failed: %v", err)
		}
		// A placeholder that differs from the name puts the value on a child line;
		// a name containing ": " puts the key in single quotes.
		if err := page.Locator("#pass-placeholder").Fill("placeholder-secret"); err != nil {
			t.Fatalf("fill failed: %v", err)
		}
		if err := page.Locator("#pass-quoted").Fill("quoted: secret"); err != nil {
			t.Fatalf("fill failed: %v", err)
		}
		// AI mode gives these no ref (not interactable) but still prints their values.
		if _, err := page.Evaluate(`() => {
			document.querySelector('#pass-covered').value = 'covered-secret';
			document.querySelector('#pass-tiny').value = 'tiny-secret';
			document.querySelector('#pass-searchbox').value = 'searchbox-secret';
			document.querySelector('#pass-combobox').value = 'combobox-secret';
			document.querySelector('#pass-regex').value = 'regex-secret';
		}`); err != nil {
			t.Fatalf("setting values failed: %v", err)
		}
		text := getTree(t)

		if !regexp.MustCompile(`textbox "Password"` + snapshotAttrsRe + `: •••`).MatchString(text) {
			t.Errorf("Expected the password value as •••:\n%s", text)
		}
		if !strings.Contains(text, "/placeholder: Enter your PIN") || !strings.Contains(text, "- text: •••") {
			t.Errorf("Expected the block-form password value as •••:\n%s", text)
		}
		// Only the value scrub hides these: their role is not textbox, or the
		// input is in an iframe with a role override. Playwright 1.62 printed a
		// name that starts and ends with "/" unquoted; 1.64 quotes it.
		for _, key := range []string{`searchbox "Search key"`, `combobox "Combo key"`, `searchbox "Frame key"`, `textbox /pw/`} {
			keyRe := regexp.QuoteMeta(key)
			if key == `textbox /pw/` {
				keyRe = `textbox (/pw/|"/pw/")`
			}
			if !regexp.MustCompile(keyRe + snapshotAttrsRe + `: •••`).MatchString(text) {
				t.Errorf("Expected %s with its value as •••:\n%s", key, text)
			}
		}
		// An empty field whose name holds ": " keeps its ref and its whole name.
		if !regexp.MustCompile(`- 'textbox "Password: 8\+ chars"` + snapshotAttrsRe + `'\n`).MatchString(text) {
			t.Errorf("Expected the empty textbox line to keep its ref:\n%s", text)
		}
		for _, part := range []string{secret, "hunter2", "correct horse", "placeholder-secret", "quoted: secret", "covered-secret", "tiny-secret", "searchbox-secret", "combobox-secret", "regex-secret", "frame-secret"} {
			if strings.Contains(text, part) {
				t.Errorf("Password value %q leaked into snapshot:\n%s", part, text)
			}
		}
		if !strings.Contains(text, `textbox "Username"`) || !strings.Contains(text, ": ada") {
			t.Errorf("Expected the username value to stay visible:\n%s", text)
		}
	})

	t.Run("hidden elements excluded from tree nodes", func(t *testing.T) {
		text := navigateAndGetTree(t, ts.URL+"/a11y-hidden")

		if !strings.Contains(text, `button "Visible Button"`) {
			t.Errorf("Expected 'Visible Button' in snapshot:\n%s", text)
		}
		// display:none and visibility:hidden content is left out.
		for _, hidden := range []string{"Hidden text", "Invisible text", "Hidden Button", "Invisible Button"} {
			if strings.Contains(text, hidden) {
				t.Errorf("Expected %q to be absent:\n%s", hidden, text)
			}
		}
		// AI mode keeps on-screen content even when it is aria-hidden, since an
		// agent may need to act on it (decision D1 on issue #123).
		if !strings.Contains(text, "Decorative Button") {
			t.Errorf("Expected aria-hidden but visible 'Decorative Button' to be kept:\n%s", text)
		}
	})

	t.Run("heading levels", func(t *testing.T) {
		text := navigateAndGetTree(t, ts.URL+"/a11y-headings")

		for _, level := range []int{1, 2, 3, 4} {
			want := fmt.Sprintf(`heading "Level %d" [level=%d]`, level, level)
			if !strings.Contains(text, want) {
				t.Errorf("Expected %s in snapshot:\n%s", want, text)
			}
		}
	})

	t.Run("lists and list items", func(t *testing.T) {
		text := navigateAndGetTree(t, ts.URL+"/a11y-lists")

		for _, want := range []string{"- list", "- listitem", "Apple", "First"} {
			if !strings.Contains(text, want) {
				t.Errorf("Expected %q in snapshot:\n%s", want, text)
			}
		}
	})

	t.Run("aria-labelledby resolves to referenced element text", func(t *testing.T) {
		text := navigateAndGetTree(t, ts.URL+"/a11y-labelledby")

		if !strings.Contains(text, `region "Settings"`) {
			t.Errorf("Expected region named 'Settings' from aria-labelledby:\n%s", text)
		}
	})

	t.Run("tree has children structure", func(t *testing.T) {
		text := navigateAndGetTree(t, ts.URL+"/a11y-semantic")

		// Children are indented one level under their parent.
		m := regexp.MustCompile(`(?m)^( *)- main` + snapshotAttrsRe + `:\n( *)- heading "Page Title"`).FindStringSubmatch(text)
		if m == nil || len(m[2]) != len(m[1])+2 {
			t.Errorf("Expected the heading nested one level under main:\n%s", text)
		}
	})

	t.Run("input type mapping", func(t *testing.T) {
		text := navigateAndGetTree(t, ts.URL+"/a11y-forms")

		// text input, email input, and textarea all map to textbox
		if count := strings.Count(text, "- textbox"); count < 3 {
			t.Errorf("Expected at least 3 textbox roles (text, email, textarea), found %d:\n%s", count, text)
		}
	})
}

// TestNavigateAndExtractTextMarkdownIntegration exercises extractTextAsMarkdownJS
// to verify that navigate_and_extract_text returns clean markdown output for
// headings, links, lists, formatting, tables, code blocks, blockquotes, and
// that it excludes hidden elements and script/style content.
func TestNavigateAndExtractTextMarkdownIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())

	handler := NavigateAndExtractTextHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig(), nil, nil)
	ctx := context.Background()
	ts := startTestHTTPServer(t)

	// extractMarkdown is a helper that calls navigate_and_extract_text and
	// returns the resulting markdown text.
	extractMarkdown := func(t *testing.T, args map[string]any) string {
		t.Helper()
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name:      "navigate_and_extract_text",
				Arguments: args,
			},
		}
		result, err := handler(ctx, req)
		if err != nil {
			t.Fatalf("Handler returned error: %v", err)
		}
		if result.IsError {
			skipIfPlaywrightNotInstalled(t, extractErrorFromResult(result))
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}
		return extractTextContent(result.Content)
	}

	// sourceOf calls navigate_and_extract_text and returns its first and last
	// blocks: the markdown and the source block's raw JSON. A challenge page
	// is read as it is, without the wait for it to clear.
	sourceOf := func(t *testing.T, url string) (string, string) {
		t.Helper()
		result := callIntegrationTool(t, handler, "navigate_and_extract_text", map[string]any{"url": url, "challengeWaitMs": 0})
		if result.IsError {
			skipIfPlaywrightNotInstalled(t, extractErrorFromResult(result))
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}
		blocks := integrationTextBlocks(t, result)
		if len(blocks) != 2 {
			t.Fatalf("got %d blocks, want markdown and source block: %q", len(blocks), blocks)
		}
		return blocks[0], blocks[1]
	}

	t.Run("source block after redirect", func(t *testing.T) {
		text, raw := sourceOf(t, ts.URL+"/redirect-to-titled")
		if !strings.Contains(text, "# Revenue") {
			t.Errorf("Expected the redirect target's text, got:\n%s", text)
		}
		src := decodeSourceBlock(t, raw)
		if src.URL != ts.URL+"/titled" {
			t.Errorf("url = %q, want the redirect target %q", src.URL, ts.URL+"/titled")
		}
		if src.HTTPStatus == nil || *src.HTTPStatus != http.StatusOK {
			t.Errorf("httpStatus = %v, want the target's 200", src.HTTPStatus)
		}
		if src.Title == nil || *src.Title != "Quarterly Report" {
			t.Errorf("title = %v", src.Title)
		}
		if strings.Contains(raw, "loadTimedOut") {
			t.Errorf("source block of a page read normally has loadTimedOut: %s", raw)
		}
	})

	t.Run("challenge page flagged", func(t *testing.T) {
		_, raw := sourceOf(t, ts.URL+"/challenge")
		src := decodeSourceBlock(t, raw)
		if src.SuspectedBlock != `title "Just a moment..."` {
			t.Errorf("suspectedBlock = %q, want the challenge title", src.SuspectedBlock)
		}
		if src.HTTPStatus == nil || *src.HTTPStatus != http.StatusOK {
			t.Errorf("httpStatus = %v, want 200", src.HTTPStatus)
		}
	})

	t.Run("empty 202 flagged", func(t *testing.T) {
		_, raw := sourceOf(t, ts.URL+"/empty-202")
		src := decodeSourceBlock(t, raw)
		if src.SuspectedBlock != "HTTP 202 with 0 characters of body text" {
			t.Errorf("suspectedBlock = %q, want the 202 reason", src.SuspectedBlock)
		}
		if src.HTTPStatus == nil || *src.HTTPStatus != http.StatusAccepted {
			t.Errorf("httpStatus = %v, want 202", src.HTTPStatus)
		}
		_, raw = sourceOf(t, ts.URL+"/empty-200")
		if src := decodeSourceBlock(t, raw); src.SuspectedBlock != "" {
			t.Errorf("empty 200 page: suspectedBlock = %q, want none", src.SuspectedBlock)
		}
	})

	t.Run("data url has no status", func(t *testing.T) {
		text, raw := sourceOf(t, "data:text/html,<html><body><p>Inline data</p></body></html>")
		if text != "Inline data" {
			t.Errorf("text = %q, want the data URL's text", text)
		}
		var fields map[string]any
		if err := json.Unmarshal([]byte(raw), &fields); err != nil {
			t.Fatalf("source block is not JSON: %v\n%s", err, raw)
		}
		if _, ok := fields["httpStatus"]; ok {
			t.Errorf("data URL source block has httpStatus: %s", raw)
		}
		if url, _ := fields["url"].(string); !strings.HasPrefix(url, "data:text/html") {
			t.Errorf("url = %q, want the data URL", url)
		}
	})

	t.Run("headings render as markdown", func(t *testing.T) {
		text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-headings"})

		if !strings.Contains(text, "# Main Title") {
			t.Errorf("Expected '# Main Title' in output, got:\n%s", text)
		}
		if !strings.Contains(text, "## Subtitle") {
			t.Errorf("Expected '## Subtitle' in output, got:\n%s", text)
		}
		if !strings.Contains(text, "### Section") {
			t.Errorf("Expected '### Section' in output, got:\n%s", text)
		}
		if !strings.Contains(text, "Body text") {
			t.Errorf("Expected 'Body text' in output, got:\n%s", text)
		}
		// Should NOT contain JSON structure
		if strings.Contains(text, `"tag"`) || strings.Contains(text, `"children"`) {
			t.Error("Output should be markdown, not JSON")
		}
	})

	t.Run("links render as markdown", func(t *testing.T) {
		text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-links"})

		if !strings.Contains(text, "[Example Site](https://example.com)") {
			t.Errorf("Expected markdown link in output, got:\n%s", text)
		}
	})

	t.Run("relative links", func(t *testing.T) {
		text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-structure"})

		if want := "[About](" + ts.URL + "/about)"; !strings.Contains(text, want) {
			t.Errorf("Expected %q in output, got:\n%s", want, text)
		}
		if !strings.Contains(text, "Script link") || strings.Contains(text, "javascript:") {
			t.Errorf("Expected javascript: link rendered as text only, got:\n%s", text)
		}
		// A link to another document keeps its fragment in the absolute URL, and a
		// link to the page itself with no fragment keeps its absolute URL.
		for _, want := range []string{
			"[Other part](" + ts.URL + "/other#s2)",
			"[This page](" + ts.URL + "/md-structure)",
		} {
			if !strings.Contains(text, want) {
				t.Errorf("Expected %q in output, got:\n%s", want, text)
			}
		}
	})

	t.Run("same-page links", func(t *testing.T) {
		for _, path := range []string{"/md-same-page", "/md-same-page#top"} {
			text := extractMarkdown(t, map[string]any{"url": ts.URL + path})

			for _, want := range []string{
				"Short: [Part 2](#s2)",
				"Full: [Part 2](#s2)",
				// An empty fragment is still a same-page link.
				"Back: [Top](#)",
			} {
				if !strings.Contains(text, want) {
					t.Errorf("loaded as %s: expected %q in output, got:\n%s", path, want, text)
				}
			}
			if strings.Contains(text, ts.URL) {
				t.Errorf("loaded as %s: expected no page URL in same-page links, got:\n%s", path, text)
			}
		}
	})

	t.Run("images", func(t *testing.T) {
		text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-structure"})

		if want := "![Logo](" + ts.URL + "/a.png)"; !strings.Contains(text, want) {
			t.Errorf("Expected %q in output, got:\n%s", want, text)
		}
	})

	t.Run("labelled empty link", func(t *testing.T) {
		text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-empty-links"})

		story := ts.URL + "/story"
		for _, want := range []string{
			"A [Full story](" + story + ") end",
			// With no aria-label, the title attribute is the label.
			"B [Titled story](" + story + ") end",
			// No label, a same-page link, and a javascript: link render nothing.
			"C end",
			"D end",
			"E end",
			// Rendered text wins over the label.
			"F [Text](" + story + ") end",
			// A blank aria-label falls through to the title.
			"G [Fallback title](" + story + ") end",
			// A label inside emphasis escapes * like page text does.
			`H **[Rated 5\* by users](` + story + `)** end`,
		} {
			if !strings.Contains(text, want) {
				t.Errorf("Expected %q in output, got:\n%s", want, text)
			}
		}
		for _, absent := range []string{"Permalink", "Menu", "Label", "javascript:", "#h2"} {
			if strings.Contains(text, absent) {
				t.Errorf("Expected no %q in output, got:\n%s", absent, text)
			}
		}
	})

	t.Run("data image keeps only alt", func(t *testing.T) {
		text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-data-image"})

		for _, want := range []string{"A Logo mark", "B Logo mark", "C mark", "D Blob logo mark"} {
			if !strings.Contains(text, want) {
				t.Errorf("Expected %q in output, got:\n%s", want, text)
			}
		}
		if strings.Contains(strings.ToLower(text), "base64") || strings.Contains(text, "blob:") || strings.Contains(text, "](") {
			t.Errorf("Expected inline image data left out, got:\n%s", text)
		}
	})

	t.Run("heading links", func(t *testing.T) {
		text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-structure"})

		if want := "## [Docs](" + ts.URL + "/x)"; !strings.Contains(text, want) {
			t.Errorf("Expected %q in output, got:\n%s", want, text)
		}
	})

	t.Run("nested table", func(t *testing.T) {
		text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-structure"})

		if n := strings.Count(text, "Outer row"); n != 1 {
			t.Errorf("Expected outer row once, found %d times:\n%s", n, text)
		}
		if n := strings.Count(text, "Inner A"); n != 1 {
			t.Errorf("Expected nested cell text once, found %d times:\n%s", n, text)
		}
		if !strings.Contains(text, "| Outer row | Inner A Inner B |") {
			t.Errorf("Expected nested table flattened into its cell, got:\n%s", text)
		}
		if want := "| Linked | [Cell link](" + ts.URL + "/cell) |"; !strings.Contains(text, want) {
			t.Errorf("Expected %q in output, got:\n%s", want, text)
		}
		// A pipe two tables deep is escaped once, by the outermost cell.
		if want := `| Piped | a\|b |`; !strings.Contains(text, want) {
			t.Errorf("Expected %q in output, got:\n%s", want, text)
		}
	})

	t.Run("form controls", func(t *testing.T) {
		text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-forms"})

		for _, want := range []string{
			`[textbox "Email": a@b.c]`,
			`[checkbox "Subscribe": checked]`,
			`[checkbox "Remember me": unchecked]`,
			`[combobox "Role": User]`,
			`[textbox "Search box": query]`,
			`[spinbutton "Quantity": 3]`,
			`[textbox "Biography": Hello there]`,
			`[radio "color": unchecked]`,
			`[button "Send"]`,
			`[button "Go"]`,
		} {
			if !strings.Contains(text, want) {
				t.Errorf("Expected %s in output, got:\n%s", want, text)
			}
		}
		if strings.Contains(text, "hidden-token-value") || strings.Contains(text, "csrf") {
			t.Errorf("type=hidden input should be skipped, got:\n%s", text)
		}
	})

	t.Run("password redaction", func(t *testing.T) {
		text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-forms"})

		if !strings.Contains(text, `[password "Password": set]`) {
			t.Errorf("Expected filled password token, got:\n%s", text)
		}
		if !strings.Contains(text, `[password "Confirm": empty]`) {
			t.Errorf("Expected empty password token, got:\n%s", text)
		}
		if strings.Contains(text, "hunter2") {
			t.Errorf("Password value must never appear in output, got:\n%s", text)
		}
	})

	t.Run("secret field redaction", func(t *testing.T) {
		text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-forms"})

		for _, want := range []string{
			`[password "Current": set]`,
			`[password "Login code": set]`,
			`[password "PIN": set]`,
			`[password "New": set]`,
			`[password "Card": set]`,
			`[password "CVC": set]`,
			`[password "Billing card": set]`,
			`[password "Code": set]`,
			`[password "Recovery phrase": set]`,
			`[password "Code area": set]`,
			`[textbox "Contact": me@example.org]`,
			`[checkbox "Masked box": checked]`,
			`[button "Masked send"]`,
			`[textbox "Echo"`,
			`[password "Custom PIN": set]`,
			`[password "Wrapped PIN": set]`,
			`[checkbox "Box": unchecked]`,
			`[textbox "Save draft"`,
		} {
			if !strings.Contains(text, want) {
				t.Errorf("Expected %s in output, got:\n%s", want, text)
			}
		}
		for _, secret := range []string{
			"shown-secret", "981234", "masked-pin", "new-secret", "4111111111111111", "737",
			"5555444433331111", "246810", "secret-phrase", "135790",
			"pre-secret", "code-secret", "typed-pin", "wrap-secret", "labelled-secret", "box-secret",
			"pre-ed-secret",
		} {
			if strings.Contains(text, secret) {
				t.Errorf("Secret value %q must never appear in output, got:\n%s", secret, text)
			}
		}
	})

	t.Run("code blocks in lists and blockquotes", func(t *testing.T) {
		text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-nested-code"})

		for _, want := range []string{
			"1. ```\n     indented\n       more\n   ```",
			// Code after prose in an item keeps the item's indent on every line.
			"1. step\n\n   ```\n     sx\n   ```",
			"- outer\n\n  - ```\n      ny\n    ```",
			"> ```\n>   quoted\n> ```",
			// In a list inside a blockquote, the fence keeps the item's indent after "> ".
			"> - s\n>\n>   ```\n>     qx\n>   ```",
			"a b",
			"```\n  x\n```",
			"c d",
			// A line inside the code that starts with a fence does not end the block.
			"```\n```\ncode\n```\n  after\n```",
			"e f",
			// Sentinel characters from every page source are stripped before the tidy
			// pass, so none of the groups pairs into a code segment.
			"g1\n\nh1", "g2\n\nh2", "g3\n\nh3", "g4\n\nh4", "g5\n\nh5", "g6\n\nh6",
			// The content next to a stripped sentinel is kept.
			"`c`", `[textbox "First": v]`, "![p](" + ts.URL + "/i.png)",
			"```\n  k  m\n```",
		} {
			if !strings.Contains(text, want) {
				t.Errorf("Expected %q in output, got:\n%s", want, text)
			}
		}
		if strings.Contains(text, "a   b") || strings.Contains(text, "c   d") || strings.Contains(text, "e   f") {
			t.Errorf("Expected prose after code blocks to be tidied, got:\n%s", text)
		}
		if strings.ContainsAny(text, "\x00\x01") {
			t.Errorf("Code block sentinels must be stripped, got:\n%q", text)
		}
	})

	t.Run("shadow dom", func(t *testing.T) {
		text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-shadow"})

		for _, want := range []string{"Shadow text before", "Shadow text after", "Second shadow root"} {
			if !strings.Contains(text, want) {
				t.Errorf("Expected shadow root text %q, got:\n%s", want, text)
			}
		}
		if n := strings.Count(text, "Slotted light text"); n != 1 {
			t.Errorf("Expected slotted light-DOM text exactly once, found %d times:\n%s", n, text)
		}
		if before, after := strings.Index(text, "Shadow text before"), strings.Index(text, "Slotted light text"); before > after {
			t.Errorf("Expected slotted text rendered in place of its slot, got:\n%s", text)
		}
		if strings.Contains(text, "Unslotted light text") {
			t.Errorf("Light-DOM children with no slot are not rendered by the browser, got:\n%s", text)
		}
	})

	t.Run("iframe placeholder", func(t *testing.T) {
		text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-iframe"})

		for _, want := range []string{
			`[iframe "Payment form": ` + ts.URL + `/md-frame-pay]`,
			`[iframe "": ` + ts.URL + `/md-headings]`,
			// A frame with no usable address has no source part.
			`[iframe "Ad"]`,
			`[iframe ""]`,
			`[iframe "Script"]`,
			// A srcdoc document replaces the src one, so src is not its address.
			`[iframe "Doc"]`,
			`[iframe "Inline doc"]`,
		} {
			if n := strings.Count(text, want); n != 1 {
				t.Errorf("Expected one %s token, found %d:\n%s", want, n, text)
			}
		}
		if n := strings.Count(text, "[iframe "); n != 7 {
			t.Errorf("Expected 7 iframe tokens, found %d:\n%s", n, text)
		}
		if strings.Contains(text, "about:") || strings.Contains(strings.ToLower(text), "data:") || strings.Contains(text, "javascript:") {
			t.Errorf("Expected no unusable frame source, got:\n%s", text)
		}
		if strings.Contains(text, "Inside titled frame") || strings.Contains(text, "Main Title") || strings.Contains(text, "Inline frame") ||
			strings.Contains(text, "Srcdoc frame") || strings.Contains(text, "Only srcdoc") {
			t.Errorf("Iframe content should be absent, got:\n%s", text)
		}
		if !strings.Contains(text, "Before frames") || !strings.Contains(text, "After frames") {
			t.Errorf("Expected surrounding text, got:\n%s", text)
		}
	})

	t.Run("unordered and ordered lists", func(t *testing.T) {
		text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-lists"})

		// Unordered list
		if !strings.Contains(text, "- Apple") {
			t.Errorf("Expected '- Apple' in output, got:\n%s", text)
		}
		if !strings.Contains(text, "- Banana") {
			t.Errorf("Expected '- Banana' in output, got:\n%s", text)
		}
		if !strings.Contains(text, "- Cherry") {
			t.Errorf("Expected '- Cherry' in output, got:\n%s", text)
		}
		// Ordered list
		if !strings.Contains(text, "1. First") {
			t.Errorf("Expected '1. First' in output, got:\n%s", text)
		}
		if !strings.Contains(text, "2. Second") {
			t.Errorf("Expected '2. Second' in output, got:\n%s", text)
		}
		if !strings.Contains(text, "3. Third") {
			t.Errorf("Expected '3. Third' in output, got:\n%s", text)
		}
	})

	t.Run("bold and italic formatting", func(t *testing.T) {
		text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-formatting"})

		if !strings.Contains(text, "**bold text**") {
			t.Errorf("Expected **bold text** in output, got:\n%s", text)
		}
		if !strings.Contains(text, "*italic text*") {
			t.Errorf("Expected *italic text* in output, got:\n%s", text)
		}
	})

	t.Run("tables render as pipe-delimited markdown", func(t *testing.T) {
		text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-table"})

		if !strings.Contains(text, "| Name | Age |") {
			t.Errorf("Expected table header row in output, got:\n%s", text)
		}
		if !strings.Contains(text, "| --- | --- |") {
			t.Errorf("Expected table separator in output, got:\n%s", text)
		}
		if !strings.Contains(text, "| Alice | 30 |") {
			t.Errorf("Expected table data row in output, got:\n%s", text)
		}
		if !strings.Contains(text, "| Bob | 25 |") {
			t.Errorf("Expected table data row in output, got:\n%s", text)
		}
		if want := `| Carol\|Dee | 40 |`; !strings.Contains(text, want) {
			t.Errorf("Expected %q, a pipe in a cell escaped once, got:\n%s", want, text)
		}
	})

	t.Run("aria table", func(t *testing.T) {
		want := "| Item | 2024 | 2023 |\n" +
			"| --- | --- | --- |\n" +
			"| Revenue | 1,000 | 900 |\n" +
			"| Net income | 200 | 180 |"
		grouped := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-aria-table", "selector": "#grouped"})
		if grouped != want {
			t.Errorf("Expected the rowgroup grid as a markdown table, got:\n%s\nwant:\n%s", grouped, want)
		}
		flat := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-aria-table", "selector": "#flat"})
		if flat != want {
			t.Errorf("Expected rows directly under the table to render the same, got:\n%s\nwant:\n%s", flat, want)
		}
	})

	t.Run("nested aria table", func(t *testing.T) {
		text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-aria-table", "selector": "#nested"})
		want := "| Key | Detail |\n| --- | --- |\n| Outer | Inner A Inner B |"
		if text != want {
			t.Errorf("Expected the nested ARIA table flattened into its cell, got:\n%s\nwant:\n%s", text, want)
		}

		mixed := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-aria-table", "selector": "#mixed"})
		if want := "| Mixed | G1 G2 |"; !strings.Contains(mixed, want) {
			t.Errorf("Expected an ARIA table in a <td> flattened into it, got:\n%s", mixed)
		}
	})

	t.Run("aria spans", func(t *testing.T) {
		text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-aria-table", "selector": "#spans"})
		want := "| Fiscal | Fiscal | Note |\n" +
			"| --- | --- | --- |\n" +
			"| FY24 | Q1 | a |\n" +
			"| | Q2 | b |"
		if text != want {
			t.Errorf("Expected aria-colspan and aria-rowspan read like colspan and rowspan, got:\n%s\nwant:\n%s", text, want)
		}
	})

	t.Run("aria table without cells renders as text", func(t *testing.T) {
		noRows := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-aria-table", "selector": "#no-rows"})
		if noRows != "Loose table text more text" {
			t.Errorf("Expected the text of an ARIA table without rows, got:\n%s", noRows)
		}
		noCells := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-aria-table", "selector": "#no-cells"})
		for _, want := range []string{"Name", "Age", "Alice", "30"} {
			if !strings.Contains(noCells, want) {
				t.Errorf("Expected %q from an ARIA table whose rows have no cells, got:\n%s", want, noCells)
			}
		}
	})

	t.Run("secret textarea as gridcell", func(t *testing.T) {
		text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-table-edges", "selector": "#textarea-cell"})
		if want := `| Code | [password "Grid code": set] |`; !strings.Contains(text, want) {
			t.Errorf("Expected %s in output, got:\n%s", want, text)
		}
		if strings.Contains(text, "123456") {
			t.Errorf("Secret textarea value must never appear in output, got:\n%s", text)
		}
	})

	t.Run("aria table keeps text outside cells", func(t *testing.T) {
		text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-table-edges", "selector": "#mixed-grid"})
		want := "Q3 results\n\n" +
			"| Item | Value |\n" +
			"| --- | --- |\n" +
			"| A | 1 note |\n" +
			"| Subtotal 42 | |"
		if text != want {
			t.Errorf("Expected the caption ahead, loose row text in the previous cell, and the cell-less row as one cell, got:\n%s\nwant:\n%s", text, want)
		}
	})

	t.Run("symbols stay in their period", func(t *testing.T) {
		text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-table-edges", "selector": "#stacked"})
		want := "| Item | | 2024 | 2023 | |\n" +
			"| --- | --- | --- | --- | --- |\n" +
			"| Revenue | $ | | $56 | |\n" +
			"| Margin | | 12.5% | | % |"
		if text != want {
			t.Errorf("Expected a blank value's symbol to stay in its own column, got:\n%s\nwant:\n%s", text, want)
		}
	})

	t.Run("symbol header stays a header", func(t *testing.T) {
		text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-table-edges", "selector": "#pct-header"})
		want := "| Item | 2024 | 2023 | % |\n| --- | --- | --- | --- |\n| Revenue | 110 | 100 | 10 |"
		if text != want {
			t.Errorf("Expected the %% header kept over its column, got:\n%s\nwant:\n%s", text, want)
		}
	})

	t.Run("symbol merge edge cases", func(t *testing.T) {
		text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-table-edges", "selector": "#symbols"})
		want := "| Item | | Value |\n" +
			"| --- | --- | --- |\n" +
			"| Lone | $ | |\n" +
			"| Euro | | €12 |\n" +
			"| Pound | | £7 |\n" +
			"| Change | | (3.1)% |"
		if text != want {
			t.Errorf("Expected a lone symbol kept and €, £, )%% merged, got:\n%s\nwant:\n%s", text, want)
		}
		if paren := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-table-edges", "selector": "#paren"}); paren != "| Loss | $(56) |\n| --- | --- |" {
			t.Errorf("Expected separate $, (, 56, ) cells to become $(56), got:\n%s", paren)
		}
	})

	t.Run("combined and overlapping spans", func(t *testing.T) {
		for _, tc := range []struct{ selector, want string }{
			{"#combined", "| Block | Block | C |\n| --- | --- | --- |\n| | | D |\n| E | F | G |"},
			{"#overrun", "| X | 1 |\n| --- | --- |\n| | 2 |"},
			{"#overlap", "| A | B | C |\n| --- | --- | --- |\n| W | | W |"},
		} {
			if text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-table-edges", "selector": tc.selector}); text != tc.want {
				t.Errorf("%s: got:\n%s\nwant:\n%s", tc.selector, text, tc.want)
			}
		}
	})

	t.Run("aria role variants", func(t *testing.T) {
		for _, tc := range []struct{ selector, want string }{
			{"#tree", "| Name | Size |\n| --- | --- |\n| src | 4 |"},
			{"#caps", "| Up | 1 |\n| --- | --- |"},
			{"#multi", "| Multi | 2 |\n| --- | --- |"},
		} {
			if text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-table-edges", "selector": tc.selector}); text != tc.want {
				t.Errorf("%s: got:\n%s\nwant:\n%s", tc.selector, text, tc.want)
			}
		}
	})

	t.Run("span copies bounded", func(t *testing.T) {
		bigHandler := NavigateAndExtractTextHandler(mgr, DefaultTimeoutConfig(), &ResponseConfig{MaxResponseChars: 1 << 22}, nil, nil)
		result := callIntegrationTool(t, bigHandler, "navigate_and_extract_text", map[string]any{
			"url": ts.URL + "/md-amplified", "selector": "#amplified",
		})
		if result.IsError {
			skipIfPlaywrightNotInstalled(t, extractErrorFromResult(result))
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}
		text := extractTextContent(result.Content)
		// Uncapped, 400 rows of a 41-character cell repeated over 100 columns is
		// about 1.7 million characters.
		if len(text) > 1000000+10000 {
			t.Errorf("Expected the table's markdown cut near 1,000,000 characters, got %d", len(text))
		}
		lines := strings.Split(text, "\n")
		if last := lines[len(lines)-1]; !strings.HasPrefix(last, "| [table truncated: ") {
			t.Errorf("Expected a truncation row at the end, got %q", last)
		}
	})

	t.Run("secret in aria cell", func(t *testing.T) {
		text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-aria-table", "selector": "#secret"})
		for _, want := range []string{`| PIN | Grid PIN [password "Grid PIN": set] |`, `| Code | [password "Cell code": set] |`} {
			if !strings.Contains(text, want) {
				t.Errorf("Expected %s in output, got:\n%s", want, text)
			}
		}
		for _, secret := range []string{"grid-secret", "cell-secret"} {
			if strings.Contains(text, secret) {
				t.Errorf("Secret value %q must never appear in output, got:\n%s", secret, text)
			}
		}
	})

	t.Run("colspan headers", func(t *testing.T) {
		text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-financial-table", "selector": "#colspan"})

		want := "| Three Months Ended | Three Months Ended | Nine Months Ended | Nine Months Ended |\n" +
			"| --- | --- | --- | --- |\n" +
			"| 2024 | 2023 | 2024 | 2023 |"
		if text != want {
			t.Errorf("Expected each header repeated over its two years, got:\n%s\nwant:\n%s", text, want)
		}
	})

	t.Run("rowspan", func(t *testing.T) {
		text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-financial-table", "selector": "#rowspan"})

		want := "| Segment | Metric | Value |\n" +
			"| --- | --- | --- |\n" +
			"| Cloud | Revenue | 100 |\n" +
			"| | Margin | 40 |\n" +
			"| Devices | Revenue | 70 |"
		if text != want {
			t.Errorf("Expected the row-spanned cell to leave an empty cell below it, got:\n%s\nwant:\n%s", text, want)
		}
	})

	t.Run("sec table compaction", func(t *testing.T) {
		text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-financial-table", "selector": "#sec"})

		want := "| Item | 2024 | 2023 |\n" +
			"| --- | --- | --- |\n" +
			"| Revenue | $1,234 | $(56) |\n" +
			"| Margin | 12.5% | 11.0% |"
		if text != want {
			t.Errorf("Expected symbol cells merged and empty columns and rows dropped, got:\n%s\nwant:\n%s", text, want)
		}
	})

	t.Run("edgar header with symbols", func(t *testing.T) {
		text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-financial-table", "selector": "#edgar"})

		want := "| | Three Months Ended | Nine Months Ended |\n" +
			"| --- | --- | --- |\n" +
			"| Net sales | $94,930 | $296,105 |\n" +
			"| Net loss | (1,200) | (3,400) |"
		if text != want {
			t.Errorf("Expected one column per period with its header above the value, got:\n%s\nwant:\n%s", text, want)
		}
	})

	t.Run("secret field in table", func(t *testing.T) {
		text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-financial-table", "selector": "#secret"})

		want := "| Field | Value |\n" +
			"| --- | --- |\n" +
			`| Password | [password "Table password": set] |` + "\n" +
			"| Fee | $5 |"
		if text != want {
			t.Errorf("Expected the password token to survive compaction, got:\n%s\nwant:\n%s", text, want)
		}
		if strings.Contains(text, "table-secret") {
			t.Errorf("Password value must never appear in output, got:\n%s", text)
		}
	})

	t.Run("grid cap", func(t *testing.T) {
		// The long table's output is past the default response budget.
		bigHandler := NavigateAndExtractTextHandler(mgr, DefaultTimeoutConfig(), &ResponseConfig{MaxResponseChars: 1 << 20}, nil, nil)
		extract := func(t *testing.T, selector string) string {
			t.Helper()
			result := callIntegrationTool(t, bigHandler, "navigate_and_extract_text", map[string]any{
				"url": ts.URL + "/md-grid-cap", "selector": selector,
			})
			if result.IsError {
				skipIfPlaywrightNotInstalled(t, extractErrorFromResult(result))
				t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
			}
			return extractTextContent(result.Content)
		}

		// One spanning cell fills all 100 columns; compaction keeps its first.
		if wide := extract(t, "#wide"); wide != "| W0 |\n| --- |" {
			t.Errorf("Expected the first cell over the whole grid and later cells dropped, got:\n%s", wide)
		}

		// joinRow renders one markdown row from its cells.
		joinRow := func(cells []string) string { return "| " + strings.Join(cells, " | ") + " |" }
		var want150 []string
		for i := 0; i < 100; i++ {
			want150 = append(want150, fmt.Sprintf("C%d", i))
		}
		wide150 := strings.Split(extract(t, "#wide150"), "\n")
		if wide150[0] != joinRow(want150) {
			t.Errorf("Expected exactly the first 100 of 150 cells, got:\n%s", wide150[0])
		}

		// B starts at column 60 and its span is clipped at column 100.
		clipHeader := append(slices.Repeat([]string{"A"}, 60), slices.Repeat([]string{"B"}, 40)...)
		clip := strings.Split(extract(t, "#clip"), "\n")
		if clip[0] != joinRow(clipHeader) {
			t.Errorf("Expected A over 60 columns and B clipped to 40, got:\n%s", clip[0])
		}
		if len(clip) < 3 || !strings.HasSuffix(clip[2], "| D99 |") {
			t.Errorf("Expected the value row clipped at D99, got:\n%v", clip[2:])
		}

		nested := extract(t, "#nested-long")
		if !strings.Contains(nested, " n5000 [table truncated: 1 more rows] |\n") || strings.Contains(nested, "n5001") {
			t.Errorf("Expected the nested table flattened with its truncation note, got tail:\n%s", nested[max(0, len(nested)-200):])
		}
		if empty := extract(t, "#empty-long"); empty != "[table truncated: 1 more rows]" {
			t.Errorf("Expected only the truncation note for a table of empty rows, got:\n%s", empty)
		}

		long := extract(t, "#long")
		var rows []string
		for _, line := range strings.Split(long, "\n") {
			if strings.HasPrefix(line, "| R") {
				rows = append(rows, line)
			}
		}
		if len(rows) != 5000 {
			t.Errorf("Expected 5000 rows, got %d", len(rows))
		}
		if len(rows) > 0 && rows[len(rows)-1] != "| R5000 |" {
			t.Errorf("Expected the last row to be R5000, got %q", rows[len(rows)-1])
		}
		if !strings.HasSuffix(long, "| R5000 |\n| [table truncated: 1000 more rows] |") {
			t.Errorf("Expected the truncation row naming 1000 rows at the end, got tail:\n%s", long[max(0, len(long)-200):])
		}
	})

	t.Run("hidden elements and script/style excluded", func(t *testing.T) {
		text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-hidden"})

		if !strings.Contains(text, "Visible paragraph") {
			t.Errorf("Expected 'Visible paragraph', got:\n%s", text)
		}
		if !strings.Contains(text, "Another visible paragraph") {
			t.Errorf("Expected 'Another visible paragraph', got:\n%s", text)
		}
		if strings.Contains(text, "Hidden paragraph") {
			t.Error("Hidden paragraph (display:none) should not appear in output")
		}
		if strings.Contains(text, "Invisible paragraph") {
			t.Error("Invisible paragraph (visibility:hidden) should not appear in output")
		}
		if strings.Contains(text, "script content") {
			t.Error("Script content should not appear in output")
		}
		if strings.Contains(text, "Aria hidden paragraph") || strings.Contains(text, "decorative icon") {
			t.Errorf("aria-hidden text should not appear in output, got:\n%s", text)
		}
		if !strings.Contains(text, "Shown label") {
			t.Errorf("Expected visible siblings of aria-hidden text, got:\n%s", text)
		}
		if strings.Contains(text, "color: red") {
			t.Error("Style content should not appear in output")
		}
	})

	t.Run("inline and fenced code blocks", func(t *testing.T) {
		text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-code"})

		// Inline code should be wrapped in backticks
		if !strings.Contains(text, "`fmt.Println`") {
			t.Errorf("Expected inline code with backticks, got:\n%s", text)
		}
		// Pre/code block content should be present
		if !strings.Contains(text, "func main()") {
			t.Errorf("Expected code block content, got:\n%s", text)
		}
		if !strings.Contains(text, "```") {
			t.Errorf("Expected fenced code block markers, got:\n%s", text)
		}
	})

	t.Run("matched elements", func(t *testing.T) {
		result := callIntegrationTool(t, handler, "navigate_and_extract_text", map[string]any{"url": ts.URL + "/md-matches", "selector": "p.n"})
		if result.IsError {
			t.Fatalf("Expected success, got error: %s", extractTextContent(result.Content))
		}
		blocks := integrationTextBlocks(t, result)
		if len(blocks) != 2 || blocks[0] != "First full" {
			t.Fatalf("blocks = %q, want the first match's text and the source block", blocks)
		}
		if src := decodeSourceBlock(t, blocks[1]); src.MatchedElements != 3 || !strings.Contains(blocks[1], `"matchedElements":3`) {
			t.Errorf("source block = %s, want matchedElements 3", blocks[1])
		}
	})

	t.Run("code lines from block spans", func(t *testing.T) {
		text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-code-lines", "selector": "#spans"})
		if want := "```\ncd my-website\n  npm run start\n    echo done\n```"; text != want {
			t.Errorf("text = %q, want %q", text, want)
		}
		// A newline text node between block lines, as highlighters emit, ends
		// the line once rather than adding a blank line.
		for _, tc := range []struct{ selector, want string }{
			{"#grid", "```\na\n  b\nc\n```"},
			{"#divs", "```\none\n  two\n```"},
			// Tab indentation before a block line is dropped, including the part
			// of a chunk that also holds the line's newline.
			{"#tabs", "```\ntabbed\nnext\n```"},
		} {
			if text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-code-lines", "selector": tc.selector}); text != tc.want {
				t.Errorf("%s: text = %q, want %q", tc.selector, text, tc.want)
			}
		}
	})

	t.Run("code lines from br", func(t *testing.T) {
		text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-code-lines", "selector": "#br"})
		if want := "```\nfirst\n  second\nthird\n```"; text != want {
			t.Errorf("text = %q, want %q", text, want)
		}
	})

	t.Run("buttons and hidden text left out of code", func(t *testing.T) {
		text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-code-lines", "selector": "#chrome"})
		if want := "```\nlet x = 1;\n```"; text != want {
			t.Errorf("text = %q, want %q", text, want)
		}
		text = extractMarkdown(t, map[string]any{"url": ts.URL + "/md-code-lines", "selector": "#hidden-line"})
		if want := "```\none\ntwo\n```"; text != want {
			t.Errorf("hidden block line: text = %q, want %q", text, want)
		}
	})

	t.Run("fence language", func(t *testing.T) {
		for _, tc := range []struct{ selector, want string }{
			{"#go", "```go\npackage main\n```"},
			{"#lang-code", "```c++\nint x;\n```"},
			{"#too-long", "```\nlong\n```"},
			{"#bad-char", "```\nbad\n```"},
			// The pre's class wins over its code's; a later code child is not read.
			{"#both-lang", "```js\nx\n```"},
			{"#second-code", "```\nab\n```"},
		} {
			if text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-code-lines", "selector": tc.selector}); text != tc.want {
				t.Errorf("%s: text = %q, want %q", tc.selector, text, tc.want)
			}
		}
	})

	// marks reads one element of the /md-inline-marks page.
	marks := func(t *testing.T, selector string) string {
		t.Helper()
		return extractMarkdown(t, map[string]any{"url": ts.URL + "/md-inline-marks", "selector": selector})
	}

	t.Run("emphasis with asterisks", func(t *testing.T) {
		if text, want := marks(t, "#em-stars"), `*obj*, *, *\*\*kw*`; text != want {
			t.Errorf("text = %q, want %q", text, want)
		}
		if text, want := marks(t, "#em-nested"), "*see **this** and [that]("+ts.URL+"/a*b)*"; text != want {
			t.Errorf("text = %q, want %q", text, want)
		}
		for _, tc := range []struct{ selector, want string }{
			// Inline code inside letterless emphasis keeps its own backslash.
			{"#em-code", "`" + `\*` + "`"},
			// Letterless emphasis inside other emphasis keeps its escapes.
			{"#em-symbols-nested", `*a \*\**`},
			{"#strong-star", "*"},
		} {
			if text := marks(t, tc.selector); text != tc.want {
				t.Errorf("%s: text = %q, want %q", tc.selector, text, tc.want)
			}
		}
	})

	t.Run("superscript and subscript", func(t *testing.T) {
		if text, want := marks(t, "#supsub"), "x^2 H_2O x^(n + 1)"; text != want {
			t.Errorf("text = %q, want %q", text, want)
		}
		if text, want := marks(t, "#sup-empty"), "x yz"; text != want {
			t.Errorf("empty sup and sub: text = %q, want %q", text, want)
		}
	})

	t.Run("citation marker unchanged", func(t *testing.T) {
		if text, want := marks(t, "#cite"), "Claim[[1]]("+ts.URL+"/other)"; text != want {
			t.Errorf("text = %q, want %q", text, want)
		}
	})

	t.Run("math from annotation", func(t *testing.T) {
		if text, want := marks(t, "#math-annotation"), `Ratio $\frac{a}{b}$ end`; text != want {
			t.Errorf("text = %q, want %q", text, want)
		}
	})

	t.Run("math from alttext", func(t *testing.T) {
		if text, want := marks(t, "#math-alttext"), `Root $\sqrt{x}$`; text != want {
			t.Errorf("text = %q, want %q", text, want)
		}
		if text := marks(t, "#math-hidden"); text != "Shown after" {
			t.Errorf("text = %q, want the hidden math left out", text)
		}
		if text, want := marks(t, "#math-block"), "Block\n$E=mc^2$"; text != want {
			t.Errorf("text = %q, want display math on its own line %q", text, want)
		}
		for _, tc := range []struct{ selector, want string }{
			// Without TeX the math renders its content.
			{"#math-plain", "Plain y"},
			// A non-TeX annotation is ignored in favor of alttext.
			{"#math-other-ann", "Alt $z$"},
			// A multi-line TeX annotation is joined onto one line.
			{"#math-multiline", "Sum $a + b$"},
		} {
			if text := marks(t, tc.selector); text != tc.want {
				t.Errorf("%s: text = %q, want %q", tc.selector, text, tc.want)
			}
		}
	})

	t.Run("blockquotes", func(t *testing.T) {
		text := extractMarkdown(t, map[string]any{"url": ts.URL + "/md-blockquote"})

		if !strings.Contains(text, "> ") {
			t.Errorf("Expected blockquote with '> ' prefix, got:\n%s", text)
		}
		if !strings.Contains(text, "famous author") {
			t.Errorf("Expected blockquote content, got:\n%s", text)
		}
	})

	t.Run("selector limits extraction scope", func(t *testing.T) {
		text := extractMarkdown(t, map[string]any{
			"url":      ts.URL + "/md-scoped",
			"selector": "#content",
		})

		if !strings.Contains(text, "Main Content") {
			t.Errorf("Expected 'Main Content' in scoped output, got:\n%s", text)
		}
		if !strings.Contains(text, "Important text") {
			t.Errorf("Expected 'Important text' in scoped output, got:\n%s", text)
		}
		// Content outside selector should not appear
		if strings.Contains(text, "Page Header") {
			t.Error("Content outside selector (#content) should not appear")
		}
		if strings.Contains(text, "Footer text") {
			t.Error("Content outside selector (#content) should not appear")
		}
	})
}

// TestNavigateAndExtractTextHTTPErrorIntegration checks that
// navigate_and_extract_text refuses pages that answer HTTP 400 or above,
// naming the status and the final URL, and leaves no temporary session behind.
func TestNavigateAndExtractTextHTTPErrorIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())

	handler := NavigateAndExtractTextHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig(), nil, nil)
	ts := startTestHTTPServer(t)

	// refused calls the tool on url and returns its error text, failing the
	// test unless it is a [-32004] error and no session is left open. A
	// challenge page is refused as it is, without the wait for it to clear.
	refused := func(t *testing.T, url string) string {
		t.Helper()
		result := callIntegrationTool(t, handler, "navigate_and_extract_text", map[string]any{"url": url, "challengeWaitMs": 0})
		text := extractTextContent(result.Content)
		if !result.IsError {
			t.Fatalf("Expected an error result, got: %s", text)
		}
		skipIfPlaywrightNotInstalled(t, extractErrorFromResult(result))
		if !strings.HasPrefix(text, "[-32004]") {
			t.Errorf("error = %q, want it to start with [-32004]", text)
		}
		if n := openContexts(pool); n != 0 {
			t.Errorf("open browser contexts after an HTTP error = %d, want none left over", n)
		}
		return text
	}

	t.Run("403 with an HTML body", func(t *testing.T) {
		text := refused(t, ts.URL+"/denied")
		if !strings.Contains(text, "403") || !strings.Contains(text, ts.URL+"/denied") {
			t.Errorf("error = %q, want it to name 403 and %s", text, ts.URL+"/denied")
		}
		if strings.Contains(text, "permission to access") {
			t.Errorf("error = %q, should not carry the block page's text", text)
		}
		if !strings.Contains(text, "bot challenge") || !strings.Contains(text, `title "Access Denied"`) {
			t.Errorf("error = %q, want it to name the bot-challenge reason", text)
		}
	})

	t.Run("challenge named in the error", func(t *testing.T) {
		text := refused(t, ts.URL+"/challenge-403")
		if !strings.Contains(text, "HTTP 403") || !strings.Contains(text, "bot challenge") || !strings.Contains(text, "Just a moment...") {
			t.Errorf("error = %q, want it to name 403 and the challenge title", text)
		}
		if strings.Contains(text, "correctly formatted") {
			t.Errorf("error = %q, want the 403 hint, not the default one about the URL's format", text)
		}
	})

	t.Run("402", func(t *testing.T) {
		text := refused(t, ts.URL+"/payment-required")
		if !strings.Contains(text, "HTTP 402") || !strings.Contains(text, pkgerrors.SuggestHTTPPaymentRequired) {
			t.Errorf("error = %q, want it to name 402 with the payment hint", text)
		}
	})

	t.Run("redirect to 404", func(t *testing.T) {
		text := refused(t, ts.URL+"/redirect-to-missing")
		if !strings.Contains(text, "HTTP 404") || !strings.Contains(text, ts.URL+"/missing") {
			t.Errorf("error = %q, want it to name 404 and the redirect target %s", text, ts.URL+"/missing")
		}
		if strings.Contains(text, "/redirect-to-missing") {
			t.Errorf("error = %q names the original URL, want only the redirect target", text)
		}
		if !strings.Contains(text, "Check the URL") || strings.Contains(text, "challenge") {
			t.Errorf("error = %q, want the 404 hint and no mention of a challenge", text)
		}
	})

	t.Run("pdf points to fetch", func(t *testing.T) {
		text := refused(t, startFetchTestServer(t).URL+"/report.pdf")
		if !strings.Contains(text, "use fetch to read it") {
			t.Errorf("error = %q, want it to name fetch", text)
		}
	})

	t.Run("no temporary session is left open", func(t *testing.T) {
		for _, path := range []string{"/denied", "/challenge-403", "/redirect-to-missing"} {
			refused(t, ts.URL+path)
			if n := openContexts(pool); n != 0 {
				t.Errorf("open browser contexts after the HTTP error at %s = %d, want none", path, n)
			}
		}
	})
}
