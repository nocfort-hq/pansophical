// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/nocfort-hq/pansophical/internal/forwarder"
	"github.com/nocfort-hq/pansophical/internal/otel"
	"github.com/nocfort-hq/pansophical/internal/proxy"
	"github.com/nocfort-hq/pansophical/internal/recorder"
	"github.com/nocfort-hq/pansophical/internal/scrub"
	"github.com/nocfort-hq/pansophical/internal/session"
	"github.com/nocfort-hq/pansophical/internal/vault"
	"github.com/nocfort-hq/pansophical/nocfort-adr/adr"
)

// Upstreams used when the user has not set their own (decision 0003).
const (
	defaultOpenAI    = "https://api.openai.com/v1"
	defaultAnthropic = "https://api.anthropic.com"
	defaultOllama    = "http://127.0.0.1:11434"
)

// Event types written by record itself.
const (
	typeProcessStart = "pansophical.process_start"
	typeProcessExit  = "pansophical.process_exit"
)

type recordFlags struct {
	sessionFlags
	identity identityFlag
	noOTel   bool
	cmd      []string
}

// sessionFlags are the recording options shared by record and proxy.
type sessionFlags struct {
	out, key, rotate, rotateSize, keep string
	encrypt                            encryptFlags
	requireRecord                      bool
	queue                              queueFlags
	redact                             redactFlags
	// requireDurable refuses an --out that would vanish with the container;
	// durableCheck (set by the command, not a flag) warns about one
	// (decision note 0012, G3).
	requireDurable, durableCheck bool
}

// queueFlags size the recorder's queue (decision note 0012, G1).
type queueFlags struct {
	size   int
	memory string
}

func (q *queueFlags) register(fs *flag.FlagSet) {
	fs.IntVar(&q.size, "queue-size", recorder.DefaultQueueSize, "calls that can wait to be written before copies are dropped and counted as a gap")
	fs.StringVar(&q.memory, "queue-memory", "512MiB", "memory the waiting copies may use before they are dropped and counted as a gap, for example 1GiB")
}

// options returns the queue limits, checked.
func (q queueFlags) options() (int, int64, error) {
	size := q.size
	if size == 0 {
		size = recorder.DefaultQueueSize
	}
	if size < 1 || size > 1<<20 {
		return 0, 0, fmt.Errorf("--queue-size %d: use 1 to %d", q.size, 1<<20)
	}
	mem := int64(recorder.DefaultQueueBytes)
	if q.memory != "" {
		n, err := parseSize(q.memory)
		if err != nil {
			return 0, 0, fmt.Errorf("--queue-memory: %w", err)
		}
		if n < 1<<20 {
			return 0, 0, fmt.Errorf("--queue-memory %s: use at least 1MiB", q.memory)
		}
		mem = n
	}
	if testHooks.queueSize > 0 {
		size = testHooks.queueSize
	}
	return size, mem, nil
}

const requireDurableHelp = "refuse to start when --out is on a file system that does not outlive the container (the container's own disk or tmpfs; Linux)"

// requireRecordHelp is the --require-record help text (decision note 0010).
const requireRecordHelp = "refuse new calls (HTTP 503, or a JSON-RPC error for MCP) while recording is known to be broken, instead of forwarding them unrecorded; a call already forwarded cannot be taken back if its copy is lost later (that is still a gap)"

// encryptFlags choose how recordings are encrypted (decision note 0008).
type encryptFlags struct {
	to       string
	off      bool
	noReport bool
}

func (e *encryptFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&e.to, "encrypt-to", "", "recording public key to encrypt to, PEM (default $PANSOPHICAL_ENCRYPT_TO or ~/.pansophical/keys/recording.pub, created on first use)")
	fs.BoolVar(&e.off, "no-encrypt", false, "write the recording unencrypted")
	fs.BoolVar(&e.noReport, "no-report", false, "write no report when the recording ends (by default: report.html, or summary.html for an encrypted recording)")
}

// publicKey returns the key to encrypt to, or nil for --no-encrypt.
func (e encryptFlags) publicKey(stderr io.Writer) (*vault.PublicKey, error) {
	if e.off {
		if e.to != "" {
			return nil, errors.New("--encrypt-to and --no-encrypt cannot be used together")
		}
		return nil, nil
	}
	path := e.to
	if path == "" {
		path = os.Getenv("PANSOPHICAL_ENCRYPT_TO")
	}
	if path != "" {
		pub, err := vault.ReadPublicKeyFile(path)
		if err != nil {
			return nil, fmt.Errorf("recording key: %w", err)
		}
		return pub, nil
	}
	privPath, pubPath, err := session.DefaultRecordingKeyPaths()
	if err != nil {
		return nil, err //nolint:wrapcheck // descriptive
	}
	pub, created, err := session.LoadOrCreateRecordingKey(privPath, pubPath)
	if err != nil {
		return nil, err //nolint:wrapcheck // descriptive
	}
	if created {
		errorf(stderr, "created recording key %s in %s; recordings are encrypted to it. Back up %s: without it, recordings cannot be read",
			pub.KeyID(), filepath.Dir(privPath), filepath.Base(privPath))
	}
	return pub, nil
}

// encryptionInfo is what process_start records say about encryption.
func encryptionInfo(sess *session.Session) string {
	if id, ok := sess.Encrypted(); ok {
		return id
	}
	return "off"
}

func (s *sessionFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&s.out, "out", "", "folder for recordings (default $PANSOPHICAL_OUT or ~/.pansophical/sessions)")
	fs.StringVar(&s.key, "key", "", "private signing key, PEM (default ~/.pansophical/keys/default.key, created on first use)")
	fs.StringVar(&s.rotate, "rotate", "", "start a new part after this long, for example 1h")
	fs.StringVar(&s.rotateSize, "rotate-size", "", "start a new part at this size, for example 100MB")
	fs.StringVar(&s.keep, "keep", "", "first delete recordings older than this, for example 14d")
	s.encrypt.register(fs)
	fs.BoolVar(&s.requireRecord, "require-record", false, requireRecordHelp)
	s.queue.register(fs)
	s.redact.register(fs)
	fs.BoolVar(&s.requireDurable, "require-durable-out", false, requireDurableHelp)
}

// checkDurable warns about, or with require refuses, an out folder whose
// contents would vanish with the container (decision note 0012, G3).
func checkDurable(out string, require, warn bool, stderr io.Writer) error {
	if !require && !warn {
		return nil
	}
	typ, gone := session.Ephemeral(out)
	if !gone {
		return nil
	}
	msg := fmt.Sprintf("recordings in %s are on the container's own disk (%s) and will be lost when it stops; mount a volume there", out, typ)
	if require {
		return errors.New(msg + " (--require-durable-out)")
	}
	errorf(stderr, "warning: %s", msg)
	return nil
}

// testHooks let the chaos tests stand in for a full or slow disk and a
// small recorder queue (decision note 0010). Nothing else sets them.
var testHooks struct {
	wrapPart  func(io.Writer) io.Writer
	queueSize int
	// statusEvery overrides how often status.json is rewritten (0 = default).
	statusEvery time.Duration
}

// openRecording checks the options, prunes old recordings if asked,
// creates the session and starts sealing, in the background, sessions that
// an earlier crashed run left in the same folder. Errors are ready to print
// after the command name.
func openRecording(s sessionFlags, stderr io.Writer) (*recording, error) {
	if err := s.redact.apply(stderr); err != nil {
		return nil, err
	}
	rotateEvery, err := parseAge(s.rotate)
	if err != nil {
		return nil, fmt.Errorf("--rotate: %w", err)
	}
	rotateBytes, err := parseSize(s.rotateSize)
	if err != nil {
		return nil, fmt.Errorf("--rotate-size: %w", err)
	}
	keep, err := parseAge(s.keep)
	if err != nil {
		return nil, fmt.Errorf("--keep: %w", err)
	}
	out := s.out
	if out == "" {
		if out, err = session.DefaultOut(); err != nil {
			return nil, err //nolint:wrapcheck // descriptive
		}
	}
	if err := session.CheckWritable(out); err != nil {
		return nil, err //nolint:wrapcheck // descriptive
	}
	queueSize, queueBytes, err := s.queue.options()
	if err != nil {
		return nil, err
	}
	if err := checkDurable(out, s.requireDurable, s.durableCheck, stderr); err != nil {
		return nil, err
	}
	if keep > 0 {
		removed, err := session.Prune(out, keep, time.Now())
		if err != nil {
			errorf(stderr, "--keep: %v", err)
		} else if len(removed) > 0 {
			errorf(stderr, "deleted %d recording(s) older than %s", len(removed), s.keep)
		}
	}
	signer, err := loadSigner(s.key, stderr)
	if err != nil {
		return nil, err
	}
	encryptTo, err := s.encrypt.publicKey(stderr)
	if err != nil {
		return nil, err
	}
	sess, err := session.Create(session.Options{
		EncryptTo:   encryptTo,
		Out:         out,
		Signer:      signer,
		Producer:    adr.Producer{Name: "pansophical", Version: version},
		RotateEvery: rotateEvery,
		RotateBytes: rotateBytes,
		WrapPart:    testHooks.wrapPart,
	})
	if err != nil {
		return nil, err //nolint:wrapcheck // prefixed
	}
	if err := sess.LockError(); err != nil {
		errorf(stderr, "warning: %v. This recording works, but if Pansophical is killed it cannot be sealed automatically (use pansophical seal --force)", err)
	}
	return &recording{Session: sess, sealing: startSealing(out, signer, s.encrypt.noReport, stderr), queueSize: queueSize, queueBytes: queueBytes}, nil
}

func parseRecordFlags(args []string, stderr io.Writer) (recordFlags, bool) {
	var f recordFlags
	fs := flag.NewFlagSet("record", flag.ContinueOnError)
	fs.SetOutput(stderr)
	f.register(fs)
	fs.Var(&f.identity, "identity-header", "request header that names who a call is for, as the app reports it (repeatable; also $PANSOPHICAL_IDENTITY_HEADERS)")
	fs.BoolVar(&f.noOTel, "no-otel", false, "do not receive OpenTelemetry traces; leave the app's OTLP settings alone")
	if err := fs.Parse(args); err != nil {
		return f, false
	}
	f.cmd = fs.Args()
	if len(f.cmd) == 0 {
		errorf(stderr, "record: give the command to run after --, for example: pansophical record -- python agent.py")
		return f, false
	}
	return f, true
}

// record runs a command with its model SDKs pointed at the local proxy and
// returns the command's exit code (2 for Pansophical's own usage errors).
func record(args []string, stderr io.Writer) int {
	f, ok := parseRecordFlags(args, stderr)
	if !ok {
		return exitUsage
	}
	ups, err := upstreamsFromEnv()
	if err != nil {
		errorf(stderr, "record: %v", err)
		return exitUsage
	}
	idHeaders, err := f.identity.headers()
	if err != nil {
		errorf(stderr, "record: %v", err)
		return exitUsage
	}
	sess, err := openRecording(f.sessionFlags, stderr)
	if err != nil {
		errorf(stderr, "record: %v", err)
		return exitUsage
	}
	actor := adr.Actor{Type: "agent", ID: truncateID(filepath.Base(f.cmd[0]))}
	rec := recorder.New(sess, recorder.Options{Actor: actor, IdentityHeaders: idHeaders, QueueSize: sess.queueSize, QueueBytes: sess.queueBytes})

	var spanSink otel.Sink
	if !f.noOTel {
		spanSink = rec.SubmitSpans
	}
	px, err := startProxies(ups, rec, spanSink, f.requireRecord, stderr)
	if err != nil {
		rec.Close()
		errorf(stderr, "record: %v", errors.Join(err, sess.Close("error")))
		return exitUsage
	}

	px.session = filepath.Base(sess.Dir())
	sess.StartStatus(session.Status{
		Mode: "record", Agent: actor.ID, Command: strings.Join(scrub.Args(f.cmd), " "), Listen: px.sup.MainAddr(),
	}, rec.Status, testHooks.statusEvery)
	if px.receiver != nil {
		if old := firstEnv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "OTEL_EXPORTER_OTLP_ENDPOINT"); old != "" {
			errorf(stderr, "OpenTelemetry traces from this run go to Pansophical instead of %s (use --no-otel to keep your setting)", scrub.String(old))
		}
	}

	code, runErr := runChild(f.cmd, px, ups, sess.Session, &actor)

	px.shutdown()
	stats := rec.Close()
	closeErr := sess.Close("completed")
	if runErr != nil {
		errorf(stderr, "record: %v", runErr)
	}
	if closeErr != nil {
		errorf(stderr, "record: could not seal the recording: %v", closeErr)
	}
	errorf(stderr, "recorded %d model call(s), %d tool call(s) and %d OpenTelemetry span(s) in %s",
		stats.ModelCalls, stats.ToolCalls, stats.Spans, sess.Dir())
	if stats.Dropped > 0 {
		errorf(stderr, "warning: %d model call(s) or span(s) could not be recorded (marked as a gap in the recording)", stats.Dropped)
	}
	if closeErr == nil {
		autoReport(sess.Dir(), f.encrypt.noReport, stderr)
	}
	sess.waitSealing()
	return code
}

func loadSigner(keyPath string, stderr io.Writer) (*adr.KeySigner, error) {
	if keyPath != "" {
		// A key given with --key is used as it is: its public key may
		// already be with auditors (decision note 0008).
		priv, err := adr.ReadPrivateKeyFile(keyPath)
		if err != nil {
			return nil, fmt.Errorf("signing key: %w", err)
		}
		if priv.MLDSA == nil {
			errorf(stderr, "warning: %s is an Ed25519-only key, so this recording is not post-quantum signed; make a hybrid key with `nocfort-adr keygen`", keyPath)
		}
		return adr.NewSigner(priv) //nolint:wrapcheck // adr errors are prefixed
	}
	privPath, pubPath, err := session.DefaultKeyPaths()
	if err != nil {
		return nil, err //nolint:wrapcheck // already descriptive
	}
	priv, change, err := session.LoadOrCreateKey(privPath, pubPath)
	if err != nil {
		return nil, err //nolint:wrapcheck // already descriptive
	}
	switch change {
	case session.KeyCreated:
		errorf(stderr, "created signing key %s (public key %s)", privPath, pubPath)
	case session.KeyUpgraded:
		errorf(stderr, "added a post-quantum ML-DSA-87 half to signing key %s; its key ID is now %s, so share the new %s with anyone who verifies your recordings", privPath, priv.Public().KeyID(), pubPath)
	}
	return adr.NewSigner(priv) //nolint:wrapcheck // adr errors are prefixed
}

type upstreams struct {
	openAI, anthropic, ollama *url.URL
}

func upstreamsFromEnv() (upstreams, error) {
	var u upstreams
	var err error
	if u.openAI, err = httpURL("OPENAI_BASE_URL", os.Getenv("OPENAI_BASE_URL"), defaultOpenAI); err != nil {
		return u, err
	}
	if u.anthropic, err = httpURL("ANTHROPIC_BASE_URL", os.Getenv("ANTHROPIC_BASE_URL"), defaultAnthropic); err != nil {
		return u, err
	}
	u.ollama, err = ollamaURL(os.Getenv("OLLAMA_HOST"))
	return u, err
}

func httpURL(name, v, def string) (*url.URL, error) {
	if v == "" {
		v = def
	}
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("%s=%q is not an http(s) URL", name, scrub.String(v))
	}
	return u, nil
}

// ollamaURL reads OLLAMA_HOST the way Ollama clients do: scheme and port
// are optional, and 0.0.0.0 means this machine.
func ollamaURL(v string) (*url.URL, error) {
	if v == "" {
		v = defaultOllama
	}
	if !strings.Contains(v, "://") {
		v = "http://" + v
	}
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("OLLAMA_HOST=%q is not a host or URL", scrub.String(v))
	}
	host, port := u.Hostname(), u.Port()
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	if port == "" {
		port = "11434"
	}
	u.Host = net.JoinHostPort(host, port)
	return u, nil
}

type proxies struct {
	secret   string
	sup      *forwarder.Supervisor // the model proxy process (decision 0007)
	otlp     net.Listener
	servers  []*http.Server
	receiver *otel.Receiver // nil with --no-otel
	session  string         // this recording's name, for MCP proxies the agent starts
	// requireRecord: calls are refused while recording is broken.
	requireRecord bool
}

func (p *proxies) otlpEndpoint() string { return "http://" + p.otlp.Addr().String() }

func (p *proxies) openAIBase() string {
	return "http://" + p.sup.MainAddr() + "/" + p.secret + "/openai"
}

func (p *proxies) anthropicBase() string {
	return "http://" + p.sup.MainAddr() + "/" + p.secret + "/anthropic"
}

// shutdown stops the forwarder (which sends its last copies) and the
// receiver. Afterwards nothing submits to the recorder.
func (p *proxies) shutdown() {
	p.sup.Stop()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, s := range p.servers {
		if s.Shutdown(ctx) != nil {
			_ = s.Close()
		}
	}
	if p.receiver != nil {
		p.receiver.Stop()
	}
}

// forwarderCommand is how record starts its model proxy process.
var forwarderCommand = func() ([]string, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("find own executable: %w", err)
	}
	return []string{exe, "forward"}, nil
}

// copySink takes the model proxy's copies: the recorder, or doctor's
// counter (decision note 0011).
type copySink interface {
	Submit(ex *proxy.Exchange)
	Lost(start time.Time, n int64, reason string)
	Refused(ex *proxy.Exchange)
	Health() recorder.Health
}

func startProxies(u upstreams, rec copySink, spans otel.Sink, requireRecord bool, stderr io.Writer) (*proxies, error) {
	var secret [16]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return nil, fmt.Errorf("proxy secret: %w", err)
	}
	p := &proxies{secret: hex.EncodeToString(secret[:]), requireRecord: requireRecord}
	command, err := forwarderCommand()
	if err != nil {
		return nil, err
	}
	p.sup, err = forwarder.Start(forwarder.Options{
		Command: command,
		Config: forwarder.Config{
			Secret: p.secret, OpenAI: u.openAI.String(), Anthropic: u.anthropic.String(), Ollama: u.ollama.String(),
			RequireRecord: requireRecord,
		},
		Sink:    rec.Submit,
		Lost:    rec.Lost,
		Healthy: func() bool { return !rec.Health().Degraded },
		Refused: rec.Refused,
		Warn:    func(format string, a ...any) { errorf(stderr, "warning: "+format, a...) },
	})
	if err != nil {
		return nil, err //nolint:wrapcheck // prefixed
	}
	if spans != nil {
		if p.otlp, err = (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0"); err != nil {
			p.sup.Stop()
			return nil, fmt.Errorf("start OpenTelemetry receiver: %w", err)
		}
		p.receiver = otel.New(spans, nil)
		s := p.receiver.Server()
		p.servers = append(p.servers, s)
		go func() { _ = s.Serve(p.otlp) }()
	}
	return p, nil
}

// childEnv is the parent's environment with the base URLs (and, unless
// --no-otel, the OTLP endpoint) replaced.
func childEnv(p *proxies) []string {
	set := map[string]string{
		parentSessionEnv:     p.session,
		"OPENAI_BASE_URL":    p.openAIBase(),
		"ANTHROPIC_BASE_URL": p.anthropicBase(),
		"OLLAMA_HOST":        p.sup.OllamaAddr(),
	}
	var drop []string
	if p.receiver != nil {
		set["OTEL_EXPORTER_OTLP_ENDPOINT"] = p.otlpEndpoint()
		set["OTEL_EXPORTER_OTLP_INSECURE"] = "true"
		drop = append(drop, "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "OTEL_EXPORTER_OTLP_TRACES_INSECURE")
	}
	return withEnv(os.Environ(), set, drop...)
}

// withEnv returns env with the variables in set replaced and those in drop
// removed; names compare without case, as Windows does.
func withEnv(env []string, set map[string]string, drop ...string) []string {
	for name := range set {
		drop = append(drop, name)
	}
	var out []string
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		keep := true
		for _, name := range drop {
			if strings.EqualFold(k, name) {
				keep = false
			}
		}
		if keep {
			out = append(out, kv)
		}
	}
	for k, v := range set {
		out = append(out, k+"="+v)
	}
	return out
}

// userCommand is the user's own command, with Pansophical's stdin and
// stderr; stdout goes to out.
func userCommand(argv []string, env []string, out io.Writer) *exec.Cmd {
	cmd := exec.CommandContext(context.Background(), argv[0], argv[1:]...) //nolint:gosec // running the user's command is the point
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, out, os.Stderr
	cmd.Env = env
	return cmd
}

func runChild(argv []string, p *proxies, u upstreams, sess *session.Session, actor *adr.Actor) (int, error) {
	cmd := userCommand(argv, childEnv(p), os.Stdout)
	start := time.Now()
	startErr := cmd.Start()
	pid := int64(0)
	if startErr == nil {
		pid = int64(cmd.Process.Pid)
	}
	_, err := sess.Append(adr.Event{
		Type:     typeProcessStart,
		Actor:    &adr.Actor{Type: "process", ID: actor.ID},
		Action:   &adr.Action{Kind: "process", Name: actor.ID},
		Decision: &adr.Decision{Outcome: "observed"},
		Body: map[string]any{
			"command":        scrub.Args(argv),
			"encryption":     encryptionInfo(sess),
			"redaction":      scrub.Describe(),
			"require_record": p.requireRecord,
			"pid":            pid,
			"os":             runtime.GOOS + "/" + runtime.GOARCH,
			"otlp":           otlpInfo(p),
			"forwarder_pid":  int64(p.sup.PID()),
			"proxy": map[string]string{
				"openai":    strings.Replace(p.openAIBase(), p.secret, "[secret]", 1),
				"anthropic": strings.Replace(p.anthropicBase(), p.secret, "[secret]", 1),
				"ollama":    p.sup.OllamaAddr(),
			},
			"upstreams": map[string]string{
				"openai":    scrub.String(u.openAI.String()),
				"anthropic": scrub.String(u.anthropic.String()),
				"ollama":    scrub.String(u.ollama.String()),
			},
		},
	})
	if err != nil {
		if startErr == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
		return exitUsage, err //nolint:wrapcheck // session errors are prefixed
	}
	if startErr != nil {
		_, _ = sess.Append(exitEvent(actor, -1, time.Since(start), startErr.Error()))
		return 127, fmt.Errorf("start %s: %w", argv[0], startErr)
	}
	stop := forwardSignals(cmd.Process)
	waitErr := cmd.Wait()
	stop()
	code, detail := exitStatus(cmd.ProcessState, waitErr)
	ev := exitEvent(actor, code, time.Since(start), detail)
	body, _ := ev.Body.(map[string]any)
	body["forwarder_restarts"] = int64(p.sup.Restarts())
	if p.receiver != nil {
		c := p.receiver.Counts()
		body["otlp"] = map[string]int64{"spans": c.Spans, "rejected_spans": c.Rejected, "log_records": c.LogRecords, "metric_requests": c.MetricRequests}
	}
	if _, err := sess.Append(ev); err != nil {
		return code, err //nolint:wrapcheck // session errors are prefixed
	}
	return code, nil
}

func otlpInfo(p *proxies) string {
	if p.receiver == nil {
		return "off"
	}
	return p.otlpEndpoint()
}

func firstEnv(names ...string) string {
	for _, n := range names {
		if v := os.Getenv(n); v != "" {
			return v
		}
	}
	return ""
}

func exitEvent(actor *adr.Actor, code int, d time.Duration, detail string) adr.Event {
	body := map[string]any{"exit_code": int64(code), "duration_ms": d.Milliseconds()}
	if detail != "" {
		body["detail"] = scrub.String(detail)
	}
	return adr.Event{
		Type:     typeProcessExit,
		Actor:    &adr.Actor{Type: "process", ID: actor.ID},
		Action:   &adr.Action{Kind: "process", Name: actor.ID},
		Decision: &adr.Decision{Outcome: "observed"},
		Body:     body,
	}
}

func truncateID(s string) string {
	s = strings.ToValidUTF8(s, "_")
	if s == "" || s == "." {
		return "agent"
	}
	if len(s) > 200 {
		s = s[:200]
	}
	return strings.ToValidUTF8(s, "_")
}

// parseAge reads a duration that also accepts a d (days) suffix: 14d, 12h, 30m.
func parseAge(s string) (time.Duration, error) {
	if s == "" {
		return 0, nil
	}
	if n, ok := strings.CutSuffix(s, "d"); ok {
		days, err := strconv.ParseFloat(n, 64)
		if err != nil || days <= 0 {
			return 0, fmt.Errorf("%q is not a positive duration such as 14d or 12h", s)
		}
		return time.Duration(days * float64(24*time.Hour)), nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%q is not a positive duration such as 14d or 12h", s)
	}
	return d, nil
}

// parseSize reads a size such as 100MB, 1GB, 512KB or 4096 (bytes). Units
// are powers of 1024.
func parseSize(s string) (int64, error) {
	if s == "" {
		return 0, nil
	}
	units := []struct {
		suffix string
		mult   int64
	}{{"GIB", 1 << 30}, {"MIB", 1 << 20}, {"KIB", 1 << 10}, {"GB", 1 << 30}, {"MB", 1 << 20}, {"KB", 1 << 10}, {"G", 1 << 30}, {"M", 1 << 20}, {"K", 1 << 10}, {"B", 1}}
	t := strings.ToUpper(strings.TrimSpace(s))
	mult := int64(1)
	for _, u := range units {
		if n, ok := strings.CutSuffix(t, u.suffix); ok {
			t, mult = strings.TrimSpace(n), u.mult
			break
		}
	}
	n, err := strconv.ParseInt(t, 10, 64)
	if err != nil || n <= 0 || n > (1<<62)/mult {
		return 0, fmt.Errorf("%q is not a size such as 100MB", s)
	}
	return n * mult, nil
}
