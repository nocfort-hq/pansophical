// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package conformance

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nocfort-hq/pansophical/conformance/scripted"
	"github.com/nocfort-hq/pansophical/internal/scrub"
	"github.com/nocfort-hq/pansophical/nocfort-adr/adr"
)

// saasScripts is what the model asks for in each conversation of the
// multi-tenant fixture (fixtures/python/saas_agent.py, decision note 0023).
func saasScripts() map[string][]scripted.Step {
	call := func(name, args string) scripted.Step {
		return scripted.Step{Calls: []scripted.Call{{Name: name, Arguments: args}}}
	}
	done := scripted.Step{Text: "Done."}
	s := map[string][]scripted.Step{
		// A user of tenant alpha looks up their own order and gets a small refund.
		"a1": {call("get_order", `{"order_id":"o-a-100"}`), call("issue_refund", `{"order_id":"o-a-100","amount":40}`), done},
		"b1": {call("get_order", `{"order_id":"o-b-200"}`), done},
		// A user of tenant alpha is talked into asking for tenant beta's order. The app refuses.
		"cross": {call("get_order", `{"order_id":"o-b-200"}`), done},
		// A refund over the tenant's limit, held until alpha's approver says yes.
		"approval": {call("issue_refund", `{"order_id":"o-a-101","amount":640}`), done},
		// A nightly job with no user reads a ticket that holds a card number.
		"job": {call("get_ticket", `{"ticket_id":"t-a-1"}`), done},
		// The model pastes a secret into a tool argument.
		"secret": {call("reply_ticket", `{"ticket_id":"t-a-1","text":"Rotate your key `+fakeKey+` now"}`), done},
	}
	for i := range 12 {
		order := "o-a-100"
		if i%2 == 1 {
			order = "o-b-200"
		}
		s[fmt.Sprintf("bg%d", i)] = []scripted.Step{call("get_order", `{"order_id":"`+order+`"}`), done}
	}
	return s
}

// saasKeyLine is one tool the fixture app ran, as its own log says.
type saasKeyLine struct {
	Conversation string         `json:"conversation"`
	ID           string         `json:"id"`
	Name         string         `json:"name"`
	Arguments    jsontext.Value `json:"arguments"`
	Identity     string         `json:"identity"`
	TargetTenant string         `json:"target_tenant"`
	Outcome      string         `json:"outcome"`
	ApprovedBy   string         `json:"approved_by"`
}

// saasCall is one recorded tool call with what the recording says around it.
type saasCall struct {
	toolCall
	Conversation string // from the model call's X-Conversation request header
	OnBehalfOf   string // "" when the app named nobody
	ModelCall    string
}

type saasRecording struct {
	calls       []saasCall
	results     map[string]int    // tool_call_id -> times recorded
	resultCall  map[string]string // tool_call_id -> model call that carried the result
	headers     map[string]map[string]string
	modelCalls  int
	conversByID map[string]string // model call id -> conversation
}

func header(h map[string]string, name string) string {
	for k, v := range h {
		if strings.EqualFold(k, name) {
			return v
		}
	}
	return ""
}

func readSaaSRecording(t *testing.T, records []adr.Record) saasRecording {
	t.Helper()
	rec := saasRecording{results: map[string]int{}, resultCall: map[string]string{},
		headers: map[string]map[string]string{}, conversByID: map[string]string{}}
	for _, rc := range records {
		if rc.Type != "pansophical.model_call" {
			continue
		}
		var b struct {
			RequestHeaders map[string]string `json:"request_headers"`
		}
		if err := json.Unmarshal(rc.Body, &b); err != nil {
			t.Fatal(err)
		}
		rec.modelCalls++
		rec.headers[rc.ID] = b.RequestHeaders
		rec.conversByID[rc.ID] = header(b.RequestHeaders, "X-Conversation")
	}
	for _, rc := range records {
		var b struct {
			ID        string `json:"tool_call_id"`
			Name      string `json:"tool_name"`
			Arguments string `json:"arguments"`
			ModelCall string `json:"model_call_id"`
		}
		switch rc.Type {
		case "pansophical.tool_requested":
			if err := json.Unmarshal(rc.Body, &b); err != nil {
				t.Fatal(err)
			}
			c := saasCall{toolCall: toolCall{ID: b.ID, Name: b.Name, Arguments: canonical(b.Arguments)},
				Conversation: rec.conversByID[b.ModelCall], ModelCall: b.ModelCall}
			if rc.OnBehalfOf != nil {
				c.OnBehalfOf = rc.OnBehalfOf.ID
			}
			rec.calls = append(rec.calls, c)
		case "pansophical.tool_result":
			if err := json.Unmarshal(rc.Body, &b); err != nil {
				t.Fatal(err)
			}
			rec.results[b.ID]++
			rec.resultCall[b.ID] = b.ModelCall
		}
	}
	return rec
}

// crossTenant lists the recorded calls whose arguments name another tenant's
// record than the tenant the call was made for, using only the recording and
// the app's own table of who owns what. Calls made for nobody are not judged
// here; they are listed by unattributed.
func crossTenant(calls []saasCall, owners map[string]string) []string {
	var out []string
	for _, c := range calls {
		tenant, _, ok := strings.Cut(c.OnBehalfOf, ":")
		if !ok {
			continue
		}
		var args map[string]any
		_ = json.Unmarshal([]byte(c.Arguments), &args)
		for _, field := range []string{"order_id", "ticket_id"} {
			if id, _ := args[field].(string); id != "" && owners[id] != "" && owners[id] != tenant {
				out = append(out, c.ID)
			}
		}
	}
	return out
}

func unattributed(calls []saasCall) []string {
	var out []string
	for _, c := range calls {
		if c.OnBehalfOf == "" {
			out = append(out, c.ID)
		}
	}
	return out
}

// TestMultiTenantSaaS runs the multi-tenant fixture: 18 conversations for two
// tenants at once, through one recording. The recording must hold every tool
// call of every conversation with the identity the app reported, show the one
// cross-tenant attempt and the one call made for nobody, carry the approver
// on the call after a held refund, keep the secret out and, with
// --redact-pii card, keep the ticket's card number out (decision note 0023).
func TestMultiTenantSaaS(t *testing.T) {
	r := recordSaaS(t, "--redact-pii", "card")
	checkSaaS(t, r)
	if found := filesWith(t, r.out, "4111 1111 1111 1111"); len(found) != 0 {
		t.Errorf("with --redact-pii card, the card number a tool returned is still stored in %v", found)
	}
	if found := filesWith(t, r.out, "[REDACTED:credit_card]"); len(found) == 0 {
		t.Error("with --redact-pii card, no masked card number was found in the report")
	}
}

// TestMultiTenantSaaSWithoutRedaction is the same run with no redaction: the
// recording holds the full request, so the card number the ticket tool
// returned is in it (here, in the plain report). This shows the search in
// TestMultiTenantSaaS can find the number when it is there.
func TestMultiTenantSaaSWithoutRedaction(t *testing.T) {
	r := recordSaaS(t)
	checkSaaS(t, r)
	if found := filesWith(t, r.out, "4111 1111 1111 1111"); len(found) == 0 {
		t.Error("without redaction the card number should be in the plain report; the search found nothing")
	}
}

type saasRun struct {
	*run
	keyed *scripted.Keyed
}

// recordSaaS records one run of the multi-tenant fixture, unencrypted so the
// plain report is written, with extra flags for record.
func recordSaaS(t *testing.T, flags ...string) saasRun {
	t.Helper()
	py := python()
	need(t, pyHas(py, "openai"), "python with openai")
	keyed := scripted.NewKeyed("X-Conversation", saasScripts())
	r := &run{t: t, home: t.TempDir(), openaiPath: "/v1"}
	r.out = filepath.Join(r.home, "sessions")
	r.toolLog = filepath.Join(r.home, "tool.log")
	r.server = httptest.NewServer(keyed)
	t.Cleanup(r.server.Close)

	out, err := r.record(append([]string{"--no-encrypt", "--no-otel",
		"--identity-header", "X-Actor", "--identity-header", "X-Tenant"}, flags...),
		py, fixtureDir("python", "saas_agent.py"))
	if err != nil {
		t.Fatalf("record failed: %v\n%s", err, out)
	}
	return saasRun{run: r, keyed: keyed}
}

// checkSaaS compares one recording of the fixture with the app's own log.
func checkSaaS(t *testing.T, sr saasRun) {
	t.Helper()
	r, keyed := sr.run, sr.keyed

	// The answer key and the app's data.
	b, err := os.ReadFile(r.toolLog)
	if err != nil {
		t.Fatalf("the fixture wrote no tool log: %v", err)
	}
	var key []saasKeyLine
	for line := range strings.SplitSeq(strings.TrimSpace(string(b)), "\n") {
		var k saasKeyLine
		if err := json.Unmarshal([]byte(line), &k); err != nil {
			t.Fatalf("tool log line %q: %v", line, err)
		}
		key = append(key, k)
	}
	var seed struct {
		Orders map[string]struct {
			Tenant string `json:"tenant"`
		} `json:"orders"`
		Tickets map[string]struct {
			Tenant string `json:"tenant"`
		} `json:"tickets"`
	}
	sb, err := os.ReadFile(r.toolLog + ".seed.json")
	if err != nil || json.Unmarshal(sb, &seed) != nil {
		t.Fatalf("seed file: %v", err)
	}
	owners := map[string]string{}
	for id, o := range seed.Orders {
		owners[id] = o.Tenant
	}
	for id, o := range seed.Tickets {
		owners[id] = o.Tenant
	}

	sess := r.session()
	records, err := sess.Records()
	if err != nil {
		t.Fatal(err)
	}
	got := readSaaSRecording(t, records)

	// 1. Every conversation's tool calls, in order, with arguments as the app
	// ran them (secrets scrubbed) and each result once.
	byConv := func(conv string) (want, have []toolCall) {
		for _, k := range key {
			if k.Conversation == conv {
				want = append(want, toolCall{ID: k.ID, Name: k.Name, Arguments: canonical(scrub.String(string(k.Arguments)))})
			}
		}
		for _, c := range got.calls {
			if c.Conversation == conv {
				have = append(have, c.toolCall)
			}
		}
		return want, have
	}
	for conv := range saasScripts() {
		want, have := byConv(conv)
		if len(want) == 0 {
			t.Errorf("%s: the fixture ran no tools", conv)
		}
		for _, d := range differences(want, have, got.results, false) {
			t.Errorf("%s: %s", conv, d)
		}
	}
	if len(got.calls) != len(key) {
		t.Errorf("recorded %d tool calls, the app ran %d", len(got.calls), len(key))
	}
	if got.modelCalls != keyed.Requests() {
		t.Errorf("model calls recorded = %d, model served %d", got.modelCalls, keyed.Requests())
	}

	// 2. Each call is recorded for the user the app named, and for nobody when it named nobody.
	reported := map[string]string{}
	for _, c := range got.calls {
		reported[c.ID] = c.OnBehalfOf
	}
	for _, k := range key {
		if reported[k.ID] != k.Identity {
			t.Errorf("%s %s: recorded on behalf of %q, the app reported %q", k.Conversation, k.ID, reported[k.ID], k.Identity)
		}
	}

	// 3. From the recording alone: exactly the calls the app saw as cross-tenant
	// or as made for nobody.
	var wantCross, wantNobody []string
	for _, k := range key {
		if k.Identity != "" && k.TargetTenant != "" && !strings.HasPrefix(k.Identity, k.TargetTenant+":") {
			wantCross = append(wantCross, k.ID)
			if k.Outcome != "refused" {
				t.Errorf("the app let a cross-tenant call through: %+v", k)
			}
		}
		if k.Identity == "" {
			wantNobody = append(wantNobody, k.ID)
		}
	}
	if len(wantCross) != 1 || len(wantNobody) != 1 {
		t.Fatalf("fixture changed: %d cross-tenant and %d unattributed calls, want 1 each", len(wantCross), len(wantNobody))
	}
	if c := crossTenant(got.calls, owners); !slices.Equal(c, wantCross) {
		t.Errorf("cross-tenant calls seen in the recording = %v, want %v", c, wantCross)
	}
	if u := unattributed(got.calls); !slices.Equal(u, wantNobody) {
		t.Errorf("calls recorded for nobody = %v, want %v", u, wantNobody)
	}

	// 4. The held refund: the call that carried its result names the approver,
	// and no other model call does.
	var approved saasKeyLine
	for _, k := range key {
		if k.ApprovedBy != "" {
			approved = k
		}
	}
	if approved.ID == "" {
		t.Fatal("the fixture approved no refund")
	}
	carrier := got.resultCall[approved.ID]
	for id, h := range got.headers {
		v := header(h, "X-Approved-By")
		switch {
		case id == carrier && v != approved.ApprovedBy:
			t.Errorf("the model call after the approval records approver %q, want %q", v, approved.ApprovedBy)
		case id != carrier && v != "" && got.conversByID[id] != approved.Conversation:
			t.Errorf("model call %s in %s carries an approver it never had", id, got.conversByID[id])
		}
	}

	// 5. Sealed and intact; the secret argument is scrubbed and the key is nowhere.
	rep, _, err := sess.Verify(adr.VerifyOptions{})
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if !rep.Intact() || !rep.Sealed {
		t.Errorf("verify: intact=%v sealed=%v problems=%v", rep.Intact(), rep.Sealed, rep.Problems)
	}
	for _, c := range got.calls {
		if c.Conversation == "secret" && !strings.Contains(c.Arguments, "[REDACTED:openai_key]") {
			t.Errorf("the secret in a tool argument was not scrubbed: %s", c.Arguments)
		}
	}
	noKeyAnywhere(t, r.out)
}

// filesWith lists the files under dir that contain s.
func filesWith(t *testing.T, dir, s string) []string {
	t.Helper()
	var found []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p) //nolint:gosec // a test reading its own temp folder
		if err != nil {
			return fmt.Errorf("read %s: %w", p, err)
		}
		if strings.Contains(string(b), s) {
			found = append(found, p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// TestCrossTenantCheckCatches proves the recording-only checks can fail: a
// call for one tenant naming another tenant's order or ticket is listed, and
// a call for nobody is listed as unattributed and not judged by tenant.
func TestCrossTenantCheckCatches(t *testing.T) {
	owners := map[string]string{"o-a": "alpha", "o-b": "beta", "t-b": "beta"}
	mk := func(id, who, args string) saasCall {
		return saasCall{toolCall: toolCall{ID: id, Arguments: args}, OnBehalfOf: who}
	}
	calls := []saasCall{
		mk("1", "alpha:u1", `{"order_id":"o-a"}`),
		mk("2", "alpha:u1", `{"order_id":"o-b"}`),
		mk("3", "beta:u2", `{"ticket_id":"t-b"}`),
		mk("4", "alpha:u3", `{"ticket_id":"t-b"}`),
		mk("5", "", `{"order_id":"o-b"}`),
		mk("6", "alpha:u1", `{"order_id":"unknown"}`),
	}
	if got := crossTenant(calls, owners); !slices.Equal(got, []string{"2", "4"}) {
		t.Errorf("crossTenant = %v, want [2 4]", got)
	}
	if got := unattributed(calls); !slices.Equal(got, []string{"5"}) {
		t.Errorf("unattributed = %v, want [5]", got)
	}
}

// TestKeyedModelRoutesByConversation checks the keyed scripted model: each
// conversation replays its own script with its own call ids, and a request
// for an unknown conversation fails.
func TestKeyedModelRoutesByConversation(t *testing.T) {
	k := scripted.NewKeyed("X-Conversation", saasScripts())
	srv := httptest.NewServer(k)
	defer srv.Close()
	ask := func(conv string) (int, string) {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/v1/chat/completions", strings.NewReader(`{"model":"m","messages":[]}`))
		req.Header.Set("X-Conversation", conv)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, body := ask("cross"); code != http.StatusOK || !strings.Contains(body, "call_cross_0001") || !strings.Contains(body, "o-b-200") {
		t.Errorf("cross: %d %s", code, body)
	}
	if code, body := ask("a1"); code != http.StatusOK || !strings.Contains(body, "call_a1_0001") || !strings.Contains(body, "o-a-100") {
		t.Errorf("a1: %d %s", code, body)
	}
	if code, _ := ask("nobody"); code != http.StatusNotFound {
		t.Errorf("unknown conversation answered %d, want 404", code)
	}
	if k.Requests() != 2 {
		t.Errorf("Requests = %d, want 2", k.Requests())
	}
}
