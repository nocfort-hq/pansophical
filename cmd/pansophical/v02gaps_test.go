// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json/v2"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nocfort-hq/pansophical/internal/recorder"
	"github.com/nocfort-hq/pansophical/internal/session"
)

// Several named upstreams in one proxy (decision note 0012, G2).
func TestProxyRoutes(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PANSOPHICAL_HOME", home)
	t.Setenv(identityHeadersEnv, "")
	up := mockUpstream(t)
	dir := filepath.Join(home, "s")
	base, stop, stderr := startProxy(t, "--upstream", "openai="+up.URL+"/v1", "--upstream", "anthropic="+up.URL, "--out", dir)
	for _, want := range []string{"OPENAI_BASE_URL=" + base + "/openai", "ANTHROPIC_BASE_URL=" + base + "/anthropic"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("hint lacks %s: %s", want, stderr.String())
		}
	}
	if status, body := post(t, base+"/openai/chat/completions", `{"model":"gpt-test","messages":[]}`, nil); status != 200 || !strings.Contains(body, "gpt-test") {
		t.Errorf("openai route = %d %s", status, body)
	}
	if status, body := post(t, base+"/anthropic/v1/messages", `{"model":"claude-test","messages":[]}`, nil); status != 200 || !strings.Contains(body, "claude-test") {
		t.Errorf("anthropic route = %d %s", status, body)
	}
	if status, _ := post(t, base+"/chat/completions", `{}`, nil); status != http.StatusNotFound {
		t.Errorf("unrouted path = %d, want 404", status)
	}
	resp, err := http.Get(base + "/healthz") //nolint:noctx // test
	if err != nil {
		t.Fatal(err)
	}
	var h healthReply
	if err := json.UnmarshalRead(resp.Body, &h); err != nil || h.Provider != "routes" || h.Routes["openai"] != "openai" || h.Routes["anthropic"] != "anthropic" {
		t.Errorf("healthz = %+v %v", h, err)
	}
	_ = resp.Body.Close()

	var stdout, errOut bytes.Buffer
	if code := run([]string{"env", base}, &stdout, &errOut); code != 0 {
		t.Fatalf("env: %d %s", code, errOut.String())
	}
	want := "export ANTHROPIC_BASE_URL='" + base + "/anthropic'\nexport OPENAI_BASE_URL='" + base + "/openai'\n"
	if stdout.String() != want {
		t.Errorf("env:\n%s\nwant:\n%s", stdout.String(), want)
	}
	if code := stop(); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	_, recs := sessionRecords(t, dir)
	models := map[string]bool{}
	for _, r := range recs {
		if r.Type == "pansophical.model_call" {
			models[r.Action.Name] = true
		}
	}
	if !models["gpt-test"] || !models["claude-test"] {
		t.Errorf("recorded models = %v", models)
	}
}

func TestProxyRoutesErrors(t *testing.T) {
	for _, tc := range []struct {
		values   []string
		provider string
	}{
		{nil, ""},
		{[]string{"https://a.example/v1", "https://b.example/v1"}, ""},
		{[]string{"a=https://a.example/v1", "a=https://b.example/v1"}, ""},
		{[]string{"healthz=https://a.example/v1"}, ""},
		{[]string{"a=https://a.example/v1", "b=https://b.example/v1"}, "openai"},
		{[]string{"local=http://127.0.0.1:11434"}, ""},
		{[]string{"x=ftp://a.example"}, ""},
	} {
		if _, err := proxyRoutes(tc.values, tc.provider); err == nil {
			t.Errorf("proxyRoutes(%v, %q) accepted", tc.values, tc.provider)
		}
	}
	routes, err := proxyRoutes([]string{"openai=https://gw.example/v1", "claude=https://api.anthropic.com", "https://x.example"}, "")
	if err == nil {
		t.Errorf("mixed named and unnamed accepted: %+v", routes)
	}
	routes, err = proxyRoutes([]string{"openai=https://gw.example/v1", "claude=https://api.anthropic.com"}, "")
	if err != nil || routes[0].provider != "openai" || routes[1].provider != "anthropic" {
		t.Errorf("routes = %+v %v", routes, err)
	}
	// A plain URL whose query has an equals sign is not a NAME=URL.
	routes, err = proxyRoutes([]string{"https://gw.example/v1?a=b"}, "")
	if err != nil || routes[0].name != "" {
		t.Errorf("plain URL = %+v %v", routes, err)
	}
}

// Queue limits (decision note 0012, G1).
func TestQueueFlags(t *testing.T) {
	size, mem, err := queueFlags{}.options()
	if err != nil || size != recorder.DefaultQueueSize || mem != recorder.DefaultQueueBytes {
		t.Errorf("defaults = %d %d %v", size, mem, err)
	}
	size, mem, err = queueFlags{size: 4096, memory: "1GiB"}.options()
	if err != nil || size != 4096 || mem != 1<<30 {
		t.Errorf("set = %d %d %v", size, mem, err)
	}
	for _, bad := range []queueFlags{{size: -1}, {size: 1<<20 + 1}, {memory: "10KB"}, {memory: "lots"}} {
		if _, _, err := bad.options(); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
	var errOut bytes.Buffer
	if code := runProxy(t.Context(), []string{"--upstream", "https://api.openai.com/v1", "--queue-size", "0x"}, io.Discard, &errOut); code != exitUsage {
		t.Errorf("bad --queue-size: %d", code)
	}
}

// The short-lived disk check (decision note 0012, G3) warns or refuses
// only where the folder really is on such a file system, so on a normal
// test disk it is silent; the mount table parsing is tested in session.
func TestCheckDurable(t *testing.T) {
	var errOut bytes.Buffer
	if err := checkDurable(t.TempDir(), true, true, &errOut); err != nil {
		t.Skipf("test temp dir is on a short-lived file system here: %v", err)
	}
	if errOut.Len() != 0 {
		t.Errorf("warned on a normal disk: %s", errOut.String())
	}
	if err := checkDurable("/dev/shm", true, false, &errOut); err == nil && isTmpfs("/dev/shm") {
		t.Error("tmpfs accepted with --require-durable-out")
	}
}

func isTmpfs(dir string) bool {
	typ, _ := session.Ephemeral(dir)
	return typ == "tmpfs"
}

// Recording key rotation (decision note 0012, G4): after keygen --rotate,
// new recordings use the new key and older ones stay readable with the
// kept key, found automatically.
func TestRecordingKeyRotation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PANSOPHICAL_HOME", home)
	t.Setenv("PANSOPHICAL_ENCRYPT_TO", "")
	t.Setenv("PANSOPHICAL_DECRYPT_KEY", "")
	out := filepath.Join(home, "sessions")
	first, _ := recordQuiet(t, out) // creates recording.key

	var kout, kerr bytes.Buffer
	if code := run([]string{"keygen", "--recording", "--rotate"}, &kout, &kerr); code != exitOK {
		t.Fatalf("keygen --rotate = %d: %s %s", code, kout.String(), kerr.String())
	}
	kept, _ := filepath.Glob(filepath.Join(home, "keys", "recording-*.key"))
	if len(kept) != 1 || !strings.Contains(kout.String(), "kept the old recording key") {
		t.Fatalf("kept keys = %v, output %s", kept, kout.String())
	}
	second, _ := recordQuiet(t, out)
	id1, _, _ := session.IsEncrypted(first)
	id2, _, _ := session.IsEncrypted(second)
	if id1 == "" || id2 == "" || id1 == id2 {
		t.Fatalf("key IDs %q and %q: the new recording should use the new key", id1, id2)
	}
	for _, dir := range []string{first, second} {
		var vout, verr bytes.Buffer
		if code := run([]string{"verify", dir}, &vout, &verr); code != exitOK {
			t.Errorf("verify %s = %d:\n%s%s", filepath.Base(dir), code, vout.String(), verr.String())
		}
	}
	var sout, serr bytes.Buffer
	if code := run([]string{"sessions", "--out", out}, &sout, &serr); code != exitOK || strings.Contains(sout.String(), "encrypted; pass --decrypt-key") {
		t.Errorf("sessions should read both recordings = %d:\n%s%s", code, sout.String(), serr.String())
	}

	// --decrypt-key is repeatable; with only the new key the old recording
	// cannot be read, with both it can.
	newKey := filepath.Join(home, "keys", "recording.key")
	var verr bytes.Buffer
	if code := run([]string{"verify", "--decrypt-key", newKey, first}, io.Discard, &verr); code == exitOK {
		t.Error("old recording read with only the new key")
	}
	if code := run([]string{"verify", "--decrypt-key", newKey, "--decrypt-key", kept[0], first}, io.Discard, &verr); code != exitOK {
		t.Errorf("verify with both keys = %d: %s", code, verr.String())
	}

	// Rotating needs a key to rotate.
	if code := run([]string{"keygen", "--recording", "--rotate", "--dir", filepath.Join(home, "empty")}, &kout, &kerr); code != exitUsage {
		t.Errorf("rotate with no key = %d", code)
	}
}
