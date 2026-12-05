// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nocfort-hq/pansophical/internal/session"
	"github.com/nocfort-hq/pansophical/internal/vault"
	"github.com/nocfort-hq/pansophical/nocfort-adr/adr"
	"github.com/nocfort-hq/pansophical/report"
)

// indexFile is the offline page `pansophical sessions --index` writes in
// the recordings folder (decision note 0013): one row per recording, with
// a link to its report. It needs no server and makes no network call.
const indexFile = "index.html"

// indexCSS is the page's only style. The page's CSP allows exactly this
// text by its hash, so the page runs no script and loads nothing.
const indexCSS = `:root{--ink:#1b1f3b;--muted:#5a5f7a;--bg:#f7f7fb;--card:#fff;--line:#e3e4ee;--brand:#1800AD;--gold:#E1B044;--ok:#1f7a4d;--warn:#b25e00;--bad:#b3261e;--live:#1f5fbf}
@media (prefers-color-scheme:dark){:root{--ink:#e8e9f3;--muted:#a3a7c2;--bg:#11132a;--card:#1a1d3a;--line:#2c3060;--brand:#a9a0ff;--gold:#e1b044;--ok:#5cc98f;--warn:#f0a050;--bad:#f08a80;--live:#7fb0ff}}
*{box-sizing:border-box}body{margin:0;background:var(--bg);color:var(--ink);font:15px/1.5 "Open Sans",system-ui,-apple-system,"Segoe UI",sans-serif}
header{border-bottom:3px solid var(--gold);background:var(--brand);color:#fff;padding:16px}header h1{margin:0;font-size:20px;font-weight:600}header p{margin:4px 0 0;opacity:.85;font-size:13px;overflow-wrap:anywhere}
main{max-width:1200px;margin:0 auto;padding:16px}.wrap{overflow-x:auto;background:var(--card);border:1px solid var(--line);border-radius:8px}
table{border-collapse:collapse;width:100%;min-width:760px}th,td{text-align:left;padding:8px 12px;border-bottom:1px solid var(--line);vertical-align:top}th{font-weight:600;color:var(--muted);font-size:13px}tr:last-child td{border-bottom:0}
td.num{text-align:right;font-variant-numeric:tabular-nums}.nw,td.num{white-space:nowrap}.cmd{max-width:360px}.cmd{color:var(--muted);font-size:13px;overflow-wrap:anywhere}a{color:var(--brand)}
.s{font-weight:600}.ok{color:var(--ok)}.warn{color:var(--warn)}.bad{color:var(--bad)}.live{color:var(--live)}.muted{color:var(--muted)}
footer{color:var(--muted);font-size:13px;margin-top:12px}`

const indexPage = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta http-equiv="Content-Security-Policy" content="{{.CSP}}">
<meta name="referrer" content="no-referrer">
<title>Pansophical recordings</title>
<style>` + "{{/* style */}}" + `</style>
</head>
<body>
<header><h1>Pansophical recordings</h1><p>{{.Out}}</p></header>
<main>
{{if .Rows}}<div class="wrap"><table>
<thead><tr><th>Recording</th><th>Started (UTC)</th><th>Agent</th><th class="num">Events</th><th class="num">Size</th><th>Check</th><th>Report</th></tr></thead>
<tbody>
{{range .Rows}}<tr><td><span class="nw">{{.Name}}</span>{{if .Command}}<div class="cmd">{{.Command}}</div>{{end}}</td><td class="nw">{{.Started}}</td><td>{{.Agent}}</td><td class="num">{{.Records}}</td><td class="num">{{.Size}}</td><td class="s {{.Class}}">{{.State}}</td><td>{{if .Link}}<a href="{{.Link}}">{{.LinkText}}</a>{{else}}<span class="muted">{{.LinkText}}</span>{{end}}</td></tr>
{{end}}</tbody>
</table></div>{{else}}<p>No recordings in this folder yet.</p>{{end}}
<footer>Written {{.Generated}} UTC by Pansophical {{.Version}}. Checked on this machine when the page was written; run <code>pansophical verify NAME</code> for a fresh check.</footer>
</main>
</body>
</html>
`

// indexStyle is the page's style block: the report's embedded Open Sans,
// then indexCSS. It is the program's own text, never data, so it goes into
// the template's source rather than through a value.
var indexStyle = report.FontFaces() + indexCSS

var indexTmpl = template.Must(template.New("index").Parse(strings.Replace(indexPage, "{{/* style */}}", indexStyle, 1)))

// indexCSP allows the page's one style block and its embedded fonts, and
// nothing else.
var indexCSP = func() string {
	sum := sha256.Sum256([]byte(indexStyle))
	return "default-src 'none'; style-src 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) +
		"'; font-src data:; base-uri 'none'; form-action 'none'"
}()

// indexRow is one row of the index page.
type indexRow struct {
	Name, Started, Agent, Command string
	Records                       int
	Size                          string
	State, Class                  string
	Link, LinkText                string
}

type indexData struct {
	CSP, Out, Generated, Version string
	Rows                         []indexRow
}

// indexRows describes each recording under out. keys decrypt encrypted
// recordings; trusted are the signing keys a check trusts.
func indexRows(out string, keys []*vault.PrivateKey, trusted map[string]adr.PublicKey) ([]indexRow, error) {
	infos, err := session.List(out, keys...)
	if err != nil {
		return nil, err //nolint:wrapcheck // descriptive
	}
	rows := make([]indexRow, 0, len(infos))
	for _, in := range infos {
		r := indexRow{Name: in.Name, Agent: dash(in.Agent), Command: in.Command, Records: in.Records, Size: humanBytes(dirSize(in.Dir)), Started: "-"}
		if !in.Started.IsZero() {
			r.Started = in.Started.Format(time.DateTime)
		}
		if len(r.Command) > 120 {
			r.Command = r.Command[:117] + "..."
		}
		switch {
		case session.State(in.Dir) == session.Running:
			r.State, r.Class = "recording now", "live"
		case in.Locked:
			r.State, r.Class = "encrypted; key not on this machine", "muted"
		case in.Problem != "":
			r.State, r.Class = "cannot be read: "+in.Problem, "bad"
		default:
			r.State, r.Class = verifyState(in.Dir, keys, trusted)
		}
		r.Link, r.LinkText = reportLink(in)
		rows = append(rows, r)
	}
	return rows, nil
}

// verifyState checks one recording as verify would and says the result in
// a few words.
func verifyState(dir string, keys []*vault.PrivateKey, trusted map[string]adr.PublicKey) (state, class string) {
	keyID, _, _ := session.IsEncrypted(dir)
	rec, err := session.Open(dir, vault.Pick(keys, keyID))
	if err != nil {
		return "cannot be read", "bad"
	}
	rep, _, err := rec.Verify(adr.VerifyOptions{TrustedKeys: trusted})
	switch {
	case err != nil:
		return "cannot be read", "bad"
	case !rep.Intact():
		return "broken: changed or damaged", "bad"
	case !rep.Sealed:
		return "intact, not sealed", "warn"
	case !rep.Clean():
		return "intact, with warnings", "warn"
	}
	return "intact and sealed", "ok"
}

// reportLink points at the recording's report, or its summary when only a
// summary was written (an encrypted recording).
func reportLink(in session.Info) (link, text string) {
	for _, f := range []struct{ file, text string }{{fullReportFile, "report"}, {summaryReportFile, "summary"}} {
		if st, err := os.Stat(filepath.Join(in.Dir, f.file)); err == nil && st.Mode().IsRegular() {
			return in.Name + "/" + f.file, f.text
		}
	}
	return "", "pansophical report " + in.Name
}

// dirSize adds up the sizes of the files under dir. Files it cannot read
// are left out: the size is a guide, not a check.
func dirSize(dir string) int64 {
	var n int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if info, ierr := d.Info(); ierr == nil {
				n += info.Size()
			}
		}
		return nil
	})
	return n
}

// buildIndex writes out/index.html and returns its path.
func buildIndex(out string, keyPaths []string, now time.Time) (string, error) {
	keys, err := decryptionKeys(keyPaths)
	if err != nil {
		return "", err
	}
	trusted, err := trustedKeys("")
	if err != nil {
		return "", err
	}
	rows, err := indexRows(out, keys, trusted)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	err = indexTmpl.Execute(&buf, indexData{CSP: indexCSP, Out: out, Generated: now.UTC().Format(time.DateTime), Version: version, Rows: rows})
	if err != nil {
		return "", fmt.Errorf("index: %w", err)
	}
	if err := writeIndex(out, buf.Bytes()); err != nil {
		return "", err
	}
	return filepath.Join(out, indexFile), nil
}

// writeIndex replaces out/index.html through a temporary file and a rename.
func writeIndex(out string, data []byte) error {
	root, err := os.OpenRoot(out) // the recordings folder must exist already
	if err != nil {
		return fmt.Errorf("index: %w", err)
	}
	defer func() { _ = root.Close() }()
	tmp := ".index.html.tmp"
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("index: %w", err)
	}
	_, werr := f.Write(data)
	if werr = errors.Join(werr, f.Close()); werr != nil {
		return errors.Join(fmt.Errorf("index: %w", werr), root.Remove(tmp))
	}
	if err := root.Rename(tmp, indexFile); err != nil {
		return errors.Join(fmt.Errorf("index: %w", err), root.Remove(tmp))
	}
	return nil
}

// refreshIndex rewrites the index after a recording ends, but only when
// the person has made one with `sessions --index`. Failures are warnings.
func refreshIndex(out string, stderr io.Writer) {
	if st, err := os.Stat(filepath.Join(out, indexFile)); err != nil || !st.Mode().IsRegular() {
		return
	}
	if _, err := buildIndex(out, nil, time.Now()); err != nil {
		errorf(stderr, "warning: could not refresh %s: %v", indexFile, err)
	}
}

// indexSummary is the line `sessions --index` prints.
func indexSummary(path string) string {
	return "wrote " + path + " (open it in a browser; it updates when a recording ends)"
}
