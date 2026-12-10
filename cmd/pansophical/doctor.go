// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nocfort-hq/pansophical/internal/doctor"
	"github.com/nocfort-hq/pansophical/internal/otel"
	"github.com/nocfort-hq/pansophical/internal/proxy"
	"github.com/nocfort-hq/pansophical/internal/recorder"
	"github.com/nocfort-hq/pansophical/internal/scrub"
	"github.com/nocfort-hq/pansophical/internal/session"
	"github.com/nocfort-hq/pansophical/internal/vault"
	"github.com/nocfort-hq/pansophical/nocfort-adr/adr"
)

// Doctor's timings (decision note 0011, section 4).
const (
	doctorGrace       = 2 * time.Second // after the first call, for calls that go around Pansophical
	doctorStopWait    = 5 * time.Second // from interrupt to kill
	doctorDefaultWait = 60 * time.Second
)

// doctorDial lets tests keep the tunnel off the internet.
var doctorDial doctor.Dialer

type doctorCheck struct {
	Name   string `json:"name"`
	State  string `json:"state"` // ok, warn or fail
	Detail string `json:"detail"`
}

type doctorApp struct {
	Command  []string `json:"command"`
	ExitCode *int     `json:"exit_code"`
	Stopped  string   `json:"stopped"` // exited, first_call, timeout or start_failed
	Seconds  float64  `json:"seconds"`
	Error    string   `json:"error,omitzero"`
}

type doctorSeen struct {
	Proxied    map[string]int `json:"proxied_calls"`
	Watched    bool           `json:"watched_around"`
	Around     map[string]int `json:"around_known_providers,omitempty"`
	Spans      int            `json:"spans"`
	GenAISpans int            `json:"genai_spans"`
	ModelSpans int            `json:"model_call_spans"`
	// SchemaURLs are the semantic-conventions versions the spans said they follow.
	SchemaURLs []string `json:"schema_urls,omitempty"`
	// UnknownGenAI are gen_ai.* attributes this Pansophical does not know.
	UnknownGenAI []string `json:"unknown_genai_attributes,omitempty"`
}

type doctorReport struct {
	Doctor  int            `json:"doctor"`
	Checks  []doctorCheck  `json:"checks"`
	App     *doctorApp     `json:"app,omitempty"`
	Seen    *doctorSeen    `json:"seen,omitempty"`
	Verdict doctor.Verdict `json:"verdict,omitzero"`
	// Notes are things worth knowing that do not change the verdict.
	Notes []string `json:"notes,omitempty"`
}

// doctorCounter takes the model proxy's copies and the receiver's spans,
// counts them and drops them: doctor records nothing.
type doctorCounter struct {
	mu      sync.Mutex
	proxied map[string]int
	first   chan struct{}
	once    sync.Once

	spans, genAI, model int
	langs               map[string]bool
	schemaURLs, unknown map[string]bool
}

func newDoctorCounter() *doctorCounter {
	return &doctorCounter{proxied: map[string]int{}, first: make(chan struct{}), langs: map[string]bool{}, schemaURLs: map[string]bool{}, unknown: map[string]bool{}}
}

func (c *doctorCounter) Submit(ex *proxy.Exchange) {
	c.mu.Lock()
	c.proxied[ex.Provider]++
	c.mu.Unlock()
	c.once.Do(func() { close(c.first) })
}

func (c *doctorCounter) Lost(time.Time, int64, string) {}
func (c *doctorCounter) Refused(*proxy.Exchange)       {}
func (c *doctorCounter) Health() recorder.Health       { return recorder.Health{} }

func (c *doctorCounter) submitSpans(b *otel.Batch) bool {
	recs, _ := otel.Map(b)
	conv := otel.ReadConventions(b)
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, u := range conv.SchemaURLs {
		c.schemaURLs[u] = true
	}
	for _, k := range conv.UnknownGenAI {
		c.unknown[k] = true
	}
	c.spans += b.Spans
	c.genAI += len(recs)
	for _, r := range recs {
		if r.Type == otel.TypeModelCall {
			c.model++
		}
	}
	for _, rs := range b.Request.GetResourceSpans() {
		for _, kv := range rs.GetResource().GetAttributes() {
			if kv.GetKey() == "telemetry.sdk.language" {
				c.langs[strings.ToLower(kv.GetValue().GetStringValue())] = true
			}
		}
	}
	return true
}

func parseDoctorFlags(args []string, stderr io.Writer) (out string, wait time.Duration, keepRunning, asJSON bool, cmd []string, ok bool) {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&out, "out", "", "recordings folder to check (default $PANSOPHICAL_OUT or ~/.pansophical/sessions); doctor writes nothing there")
	fs.DurationVar(&wait, "timeout", doctorDefaultWait, "stop the app after this long if it has not made a model call or exited")
	fs.BoolVar(&keepRunning, "keep-running", false, "do not stop the app after its first model call; wait for it to exit or the timeout")
	fs.BoolVar(&asJSON, "json", false, "print the result as one JSON object")
	if err := fs.Parse(args); err != nil {
		return "", 0, false, false, nil, false
	}
	cmd = fs.Args()
	if len(cmd) == 0 || wait <= 0 {
		errorf(stderr, "usage: pansophical doctor [--out DIR] [--timeout DUR] [--keep-running] [--json] -- CMD [ARGS]")
		return "", 0, false, false, nil, false
	}
	return out, wait, keepRunning, asJSON, cmd, true
}

// doctorCommand is `pansophical doctor -- CMD`: it runs CMD the way record
// would, records nothing, and says whether its model calls can be recorded
// and what one change makes it so (decision note 0011). The app's standard
// output goes to standard error, so standard output holds only the result.
func doctorCommand(args []string, stdout, stderr io.Writer) int {
	out, wait, keepRunning, asJSON, argv, ok := parseDoctorFlags(args, stderr)
	if !ok {
		return exitUsage
	}
	rep := doctorReport{Doctor: 1}
	checks, ups, watch := doctorChecks(out)
	rep.Checks = checks
	if slices.ContainsFunc(checks, func(c doctorCheck) bool { return c.State == "fail" }) {
		printDoctor(stdout, rep, asJSON)
		return exitUsage
	}

	count := newDoctorCounter()
	px, err := startProxies(ups, count, count.submitSpans, false, stderr)
	if err != nil {
		errorf(stderr, "doctor: %v", err)
		return exitUsage
	}
	env := childEnv(px)
	var tunnel *doctor.Tunnel
	if watch {
		if tunnel, err = doctor.StartTunnel(doctorDial); err != nil {
			px.shutdown()
			errorf(stderr, "doctor: %v", err)
			return exitUsage
		}
		// No proxy was set (or the tunnel would be off), so the app's own
		// NO_PROXY meant nothing; replacing it lets doctor see every host.
		const noProxy = "localhost,127.0.0.1,::1"
		env = withEnv(env, map[string]string{
			"HTTPS_PROXY": tunnel.URL(), "HTTP_PROXY": tunnel.URL(),
			"https_proxy": tunnel.URL(), "http_proxy": tunnel.URL(),
			"NO_PROXY": noProxy, "no_proxy": noProxy,
		})
	}
	rep.App = runDoctorApp(argv, env, wait, keepRunning, count.first, stderr)
	px.shutdown() // the forwarder hands over its last copies first
	obs := doctor.Observation{}
	if tunnel != nil {
		_ = tunnel.Close()
		obs.Direct = tunnel.Hosts()
	}
	count.mu.Lock()
	obs.Proxied = count.proxied
	obs.Spans, obs.GenAISpans, obs.ModelSpans = count.spans, count.genAI, count.model
	for l := range count.langs {
		obs.Languages = append(obs.Languages, l)
	}
	schemaURLs, unknown := sortedKeys(count.schemaURLs), sortedKeys(count.unknown)
	count.mu.Unlock()
	sort.Strings(obs.Languages)

	rep.Verdict = doctor.Diagnose(obs)
	rep.Seen = &doctorSeen{Proxied: obs.Proxied, Watched: obs.Direct != nil, Spans: obs.Spans, GenAISpans: obs.GenAISpans, ModelSpans: obs.ModelSpans, SchemaURLs: schemaURLs, UnknownGenAI: unknown}
	if len(unknown) > 0 {
		shown := unknown
		if len(shown) > 10 {
			shown = append(slices.Clone(shown[:10]), fmt.Sprintf("and %d more", len(unknown)-10))
		}
		rep.Notes = append(rep.Notes, "The spans carry GenAI attributes this Pansophical does not know ("+strings.Join(shown, ", ")+"). They come from newer or custom conventions"+
			schemaSuffix(schemaURLs)+". They are still kept in each span's attribute summary, but fields Pansophical fills from known names (model, tokens, tool name) may be missing for them.")
	}
	for _, s := range rep.Verdict.Skipped {
		if rep.Seen.Around == nil {
			rep.Seen.Around = map[string]int{}
		}
		rep.Seen.Around[s.Host] = s.Calls
	}
	printDoctor(stdout, rep, asJSON)
	if rep.Verdict.Ready {
		return exitOK
	}
	return exitInvalid
}

// doctorChecks runs the checks that come before the app starts (section 2).
func doctorChecks(out string) ([]doctorCheck, upstreams, bool) {
	var checks []doctorCheck
	add := func(name, state, format string, a ...any) {
		checks = append(checks, doctorCheck{Name: name, State: state, Detail: scrub.String(fmt.Sprintf(format, a...))})
	}
	if out == "" {
		var err error
		if out, err = session.DefaultOut(); err != nil {
			add("recordings folder", "fail", "%v", err)
		}
	}
	if out != "" {
		if err := session.CheckWritable(out); err != nil {
			add("recordings folder", "fail", "%v. In a container, use a mounted volume and pass it with --out or PANSOPHICAL_OUT", err)
		} else {
			add("recordings folder", "ok", "%s is writable", out)
			if err := session.CheckLocking(out); err != nil {
				add("session lock", "warn", "locks do not work in %s (%v): if Pansophical is killed, its recording there cannot be sealed automatically", out, err)
			} else {
				add("session lock", "ok", "crashed recordings in %s can be sealed automatically", out)
			}
			if typ, gone := session.Ephemeral(out); gone {
				add("recordings storage", "warn", "%s is on the container's own disk (%s): recordings there are lost when it stops; mount a volume (record, proxy and mcp take --require-durable-out to refuse this)", out, typ)
			}
		}
	}
	checks = append(checks, keyChecks()...)

	ups, err := upstreamsFromEnv()
	if err != nil {
		add("provider addresses", "fail", "%v", err)
	} else {
		var set []string
		for _, name := range []string{"OPENAI_BASE_URL", "ANTHROPIC_BASE_URL", "OLLAMA_HOST"} {
			if v := os.Getenv(name); v != "" {
				set = append(set, name+"="+v)
			}
		}
		if len(set) == 0 {
			add("provider addresses", "ok", "record forwards to the providers' public addresses")
		} else {
			add("provider addresses", "ok", "record forwards calls to the addresses set here: %s", strings.Join(set, ", "))
		}
	}
	watch := true
	if v := firstEnv("HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"); v != "" {
		watch = false
		add("calls around Pansophical", "warn", "a proxy is already set for this shell, so doctor leaves it alone and cannot watch for calls that go around Pansophical")
	} else {
		add("calls around Pansophical", "ok", "watched through a local tunnel that sees only host names")
	}
	return checks, ups, watch
}

// keyChecks look at the signing and recording keys without creating them.
func keyChecks() []doctorCheck {
	var out []doctorCheck
	priv, _, err := session.DefaultKeyPaths()
	switch {
	case err != nil:
		out = append(out, doctorCheck{"signing key", "fail", err.Error()})
	default:
		if _, statErr := os.Stat(priv); errors.Is(statErr, os.ErrNotExist) {
			out = append(out, doctorCheck{"signing key", "ok", "none yet; the first recording creates " + priv})
		} else if _, err := adr.ReadPrivateKeyFile(priv); err != nil {
			out = append(out, doctorCheck{"signing key", "fail", scrub.String(err.Error())})
		} else {
			out = append(out, doctorCheck{"signing key", "ok", priv})
		}
	}
	if to := os.Getenv("PANSOPHICAL_ENCRYPT_TO"); to != "" {
		if _, err := vault.ReadPublicKeyFile(to); err != nil {
			return append(out, doctorCheck{"recording key", "fail", "PANSOPHICAL_ENCRYPT_TO: " + scrub.String(err.Error())})
		}
		return append(out, doctorCheck{"recording key", "ok", "recordings are encrypted to " + to})
	}
	_, pub, err := session.DefaultRecordingKeyPaths()
	if err != nil {
		return append(out, doctorCheck{"recording key", "fail", err.Error()})
	}
	if _, err := os.Stat(pub); errors.Is(err, os.ErrNotExist) {
		return append(out, doctorCheck{"recording key", "warn", "none yet; the first recording creates one next to " + pub + ". Back up recording.key: without it, recordings cannot be read"})
	}
	if _, err := vault.ReadPublicKeyFile(pub); err != nil {
		return append(out, doctorCheck{"recording key", "fail", scrub.String(err.Error())})
	}
	return append(out, doctorCheck{"recording key", "ok", "recordings are encrypted to " + pub})
}

// runDoctorApp runs the app until it exits, a little after its first
// model call (unless keepRunning), or the timeout.
func runDoctorApp(argv, env []string, wait time.Duration, keepRunning bool, first <-chan struct{}, stderr io.Writer) *doctorApp {
	app := &doctorApp{Command: scrub.Args(argv)}
	cmd := userCommand(argv, env, stderr)
	start := time.Now()
	if err := cmd.Start(); err != nil {
		app.Stopped, app.Error = "start_failed", scrub.String(err.Error())
		return app
	}
	stopSignals := forwardSignals(cmd.Process)
	defer stopSignals()
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()

	timeout := time.NewTimer(wait)
	defer timeout.Stop()
	var grace <-chan time.Time
	if keepRunning {
		first = nil
	}
	var waitErr error
	done := false
	for !done {
		select {
		case waitErr = <-exited:
			app.Stopped, done = "exited", true
		case <-first:
			first, grace = nil, time.After(doctorGrace)
		case <-grace:
			app.Stopped = "first_call"
			waitErr, done = stopApp(cmd.Process, exited), true
		case <-timeout.C:
			app.Stopped = "timeout"
			waitErr, done = stopApp(cmd.Process, exited), true
		}
	}
	app.Seconds = time.Since(start).Round(100 * time.Millisecond).Seconds()
	if app.Stopped == "exited" {
		code, _ := exitStatus(cmd.ProcessState, waitErr)
		app.ExitCode = &code
	}
	return app
}

// stopApp interrupts the app, then kills it if it has not exited after
// doctorStopWait.
func stopApp(p *os.Process, exited <-chan error) error {
	_ = interrupt(p)
	select {
	case err := <-exited:
		return err
	case <-time.After(doctorStopWait):
		_ = p.Kill()
		return <-exited
	}
}

func printDoctor(w io.Writer, rep doctorReport, asJSON bool) {
	if asJSON {
		_ = json.MarshalWrite(w, rep, jsontext.WithIndent("  "))
		_, _ = io.WriteString(w, "\n")
		return
	}
	var b strings.Builder
	b.WriteString("Pansophical doctor\n\nChecks\n")
	for _, c := range rep.Checks {
		fmt.Fprintf(&b, "  %-4s  %s: %s\n", c.State, c.Name, c.Detail)
	}
	if rep.App == nil {
		b.WriteString("\nFix the failed check, then run doctor again.\n")
		_, _ = io.WriteString(w, b.String())
		return
	}
	a := rep.App
	b.WriteString("\nApp\n  " + strings.Join(a.Command, " ") + "\n  ")
	switch a.Stopped {
	case "start_failed":
		b.WriteString("could not start: " + a.Error)
	case "exited":
		fmt.Fprintf(&b, "exited with code %d after %.1fs", *a.ExitCode, a.Seconds)
	case "first_call":
		fmt.Fprintf(&b, "stopped %s after its first model call (%.1fs in all)", doctorGrace, a.Seconds)
	case "timeout":
		fmt.Fprintf(&b, "stopped at the %.0fs timeout", a.Seconds)
	}
	s := rep.Seen
	b.WriteString("\n\nSeen\n")
	fmt.Fprintf(&b, "  model calls through Pansophical: %s\n", countList(s.Proxied))
	switch {
	case !s.Watched:
		b.WriteString("  calls around Pansophical: not watched\n")
	case len(s.Around) == 0:
		b.WriteString("  calls around Pansophical to known model providers: none\n")
	default:
		fmt.Fprintf(&b, "  calls around Pansophical to known model providers: %s\n", countList(s.Around))
	}
	fmt.Fprintf(&b, "  OpenTelemetry spans: %d (%d GenAI, %d model calls)\n", s.Spans, s.GenAISpans, s.ModelSpans)
	if len(s.SchemaURLs) > 0 {
		fmt.Fprintf(&b, "  semantic conventions they follow: %s\n", strings.Join(s.SchemaURLs, ", "))
	}
	v := rep.Verdict
	b.WriteString("\nVerdict\n  " + v.Summary + "\n")
	if len(v.Advice) > 0 {
		b.WriteString("\nWhat to change\n")
		for _, line := range v.Advice {
			b.WriteString("  - " + line + "\n")
		}
	}
	if len(rep.Notes) > 0 {
		b.WriteString("\nNotes\n")
		for _, n := range rep.Notes {
			b.WriteString("  - " + n + "\n")
		}
	}
	b.WriteString("\n" + v.Rollback + "\n")
	_, _ = io.WriteString(w, b.String())
}

func countList(m map[string]int) string {
	if len(m) == 0 {
		return "none"
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s %d", k, m[k]))
	}
	return strings.Join(parts, ", ")
}

func sortedKeys(m map[string]bool) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func schemaSuffix(urls []string) string {
	if len(urls) == 0 {
		return " (the spans name no schema version)"
	}
	return " (schema " + strings.Join(urls, ", ") + ")"
}
