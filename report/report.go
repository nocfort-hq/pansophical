// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

// Package report renders NOCFort ADR records as one self-contained HTML
// page (decision note 0009). It reads records only: it has no dependency on
// how or where they are stored, so other tools can reuse it.
//
// The API is v0 and may change.
package report

import (
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"errors"
	"fmt"
	"html/template"
	"io"
	"strings"
	"time"

	"github.com/nocfort-hq/pansophical/nocfort-adr/adr"
)

// Mode says how much of the recording the page shows.
type Mode int

const (
	// Full shows everything, payloads included.
	Full Mode = iota
	// Redacted keeps the structure and replaces each payload with its
	// SHA-256 and length, so the copy can be shared.
	Redacted
	// Summary is stricter than Redacted: payloads and every content hash
	// are left out. It is the page written next to an encrypted recording.
	Summary
)

func (m Mode) String() string {
	switch m {
	case Full:
		return "full"
	case Redacted:
		return "redacted"
	case Summary:
		return "summary"
	}
	return fmt.Sprintf("Mode(%d)", int(m))
}

// Defaults for Options.
const (
	DefaultMaxBody  = 256 << 10
	DefaultMaxTotal = 64 << 20
)

// Meta describes the recording around the records.
type Meta struct {
	// Name is the recording's name, shown as the page title.
	Name string
	// RecordingKeyID is the key an encrypted recording is encrypted to, or
	// empty when it is not encrypted.
	RecordingKeyID string
	// Generator names the software that wrote the page, such as
	// "pansophical 0.1.0".
	Generator string
	// FullReportHint is shown on summary and redacted pages, for example
	// the command that writes the full page.
	FullReportHint string
}

// Input is what the page is made from.
type Input struct {
	// Records are the chain's records in order, all parts together.
	Records []adr.Record
	// Verify is the verification result, or nil when not verified.
	Verify *adr.Report
	// Blob returns a payload by its hash. Nil when payloads are not
	// available. Only Full pages read payloads.
	Blob func(hash string) ([]byte, error)
	Meta Meta
}

// Options control rendering.
type Options struct {
	Mode Mode
	// MaxBody is how much of each payload a Full page shows.
	MaxBody int
	// MaxTotal bounds all payloads shown on a Full page together.
	MaxTotal int64
	// Now is the generation time shown on the page.
	Now func() time.Time
}

//go:embed assets/page.html assets/style.css assets/app.js assets/logo.svg assets/logo-ondark.svg assets/open-sans-400.woff2 assets/open-sans-600.woff2
var assets embed.FS

var (
	pageTmpl *template.Template
	style    string // CSS with the fonts inlined
	script   string
	logoURL  template.URL
	csp      string
	// fontFaces declares the embedded Open Sans faces as data: URLs.
	fontFaces string
)

// FontFaces returns CSS @font-face rules for the embedded Open Sans
// (regular and semibold) as data: URLs, for other offline pages that
// follow the same brand. A page that uses it needs font-src data: in its
// Content-Security-Policy.
func FontFaces() string { return fontFaces }

func init() {
	css := mustRead("assets/style.css")
	fonts := fmt.Sprintf(`@font-face{font-family:"Open Sans";font-style:normal;font-weight:400;font-display:swap;src:url(data:font/woff2;base64,%s) format("woff2")}`+
		`@font-face{font-family:"Open Sans";font-style:normal;font-weight:600;font-display:swap;src:url(data:font/woff2;base64,%s) format("woff2")}`,
		base64.StdEncoding.EncodeToString(mustReadBytes("assets/open-sans-400.woff2")),
		base64.StdEncoding.EncodeToString(mustReadBytes("assets/open-sans-600.woff2")))
	fontFaces = fonts
	// The dark logo is a CSS background (an <img> cannot switch on the theme
	// from a data: URL), added before the style is hashed for the CSP.
	darkLogo := "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(mustReadBytes("assets/logo-ondark.svg"))
	css += "@media (prefers-color-scheme:dark){.logo{display:none}.top::before{content:\"\";flex:none;width:33px;height:40px;background:url(" + darkLogo + ") center/contain no-repeat}}\n"
	style = fonts + css
	script = mustRead("assets/app.js")
	logoURL = template.URL("data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(mustReadBytes("assets/logo.svg"))) //nolint:gosec // embedded asset, not data
	csp = "default-src 'none'; style-src '" + cspHash(style) + "'; script-src '" + cspHash(script) +
		"'; img-src data:; font-src data:; base-uri 'none'; form-action 'none'"
	pageTmpl = template.Must(template.New("page").Funcs(template.FuncMap{
		"css": func() template.CSS { return template.CSS(style) }, //nolint:gosec // embedded asset, not data
		"js":  func() template.JS { return template.JS(script) },  //nolint:gosec // embedded asset, not data
	}).Parse(mustRead("assets/page.html")))
}

func mustReadBytes(name string) []byte {
	b, err := assets.ReadFile(name)
	if err != nil {
		panic(err)
	}
	return b
}

// mustRead returns a text asset with LF line ends, so a checkout or build
// that turned them into CRLF (Windows) still makes the same page and the
// same CSP hashes. Browsers turn CRLF into LF before hashing an inline
// element, so a CR left in would also break the page's own CSP.
func mustRead(name string) string {
	return strings.ReplaceAll(string(mustReadBytes(name)), "\r\n", "\n")
}

func cspHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return "sha256-" + base64.StdEncoding.EncodeToString(sum[:])
}

// Render writes the page for in to w.
func Render(w io.Writer, in Input, opts Options) error {
	if opts.Mode < Full || opts.Mode > Summary {
		return errors.New("report: unknown mode")
	}
	if opts.MaxBody <= 0 {
		opts.MaxBody = DefaultMaxBody
	}
	if opts.MaxTotal <= 0 {
		opts.MaxTotal = DefaultMaxTotal
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	p := build(in, opts)
	if err := pageTmpl.Execute(w, p); err != nil {
		return fmt.Errorf("report: %w", err)
	}
	return nil
}
