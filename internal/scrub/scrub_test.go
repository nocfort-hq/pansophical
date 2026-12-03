// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package scrub

import (
	"net/http"
	"reflect"
	"strings"
	"testing"
)

// Fake credentials, built at run time so secret scanners do not flag the source.
var (
	fakeOpenAI    = "sk-proj-" + strings.Repeat("A1b2", 8)
	fakeAnthropic = "sk-ant-api03-" + strings.Repeat("Zz9_", 6)
	fakeAWS       = "AKIA" + "ABCDEFGHIJKLMNOP"
	fakeGitHub    = "ghp_" + strings.Repeat("x1Y2", 9)
	fakeSlack     = "xoxb-" + "1234567890-abcdefghij"
	fakeGoogle    = "AIza" + strings.Repeat("Sy0_", 8) + "abc"
	fakeJWT       = "eyJ" + "hbGciOiJIUzI1NiJ9" + ".eyJ" + "zdWIiOiIxMjM0NTYifQ" + "." + "c2lnbmF0dXJlLXZhbHVl"
	fakePEM       = "-----BEGIN PRIVATE KEY-----\nMIIBVQIBADANBg\n-----END PRIVATE KEY-----"
)

func TestString(t *testing.T) {
	for kind, secret := range map[string]string{
		"openai_key": fakeOpenAI, "anthropic_key": fakeAnthropic, "aws_access_key": fakeAWS,
		"github_token": fakeGitHub, "slack_token": fakeSlack, "google_api_key": fakeGoogle,
		"jwt": fakeJWT, "private_key": fakePEM, "bearer_token": "Bearer abcdefghijklmnop1234",
	} {
		in := `{"note":"key is ` + secret + ` ok"}`
		got := String(in)
		if strings.Contains(got, secret) {
			t.Errorf("%s: secret survived: %s", kind, got)
		}
		if !strings.Contains(got, "[REDACTED:") {
			t.Errorf("%s: no marker: %s", kind, got)
		}
		if string(Bytes([]byte(in))) != got {
			t.Errorf("%s: Bytes and String differ", kind)
		}
	}
	plain := "nothing secret here, sk-short"
	if String(plain) != plain {
		t.Errorf("changed plain text: %q", String(plain))
	}
}

func TestHeaders(t *testing.T) {
	h := http.Header{
		"Authorization":      {"Bearer " + fakeOpenAI},
		"X-Api-Key":          {fakeAnthropic},
		"Cookie":             {"a=b"},
		"X-Custom-Token":     {"t"},
		"Openai-Project-Key": {"k"},
		"Idempotency-Key":    {"abc"},
		"Content-Type":       {"application/json"},
		"X-Note":             {"uses " + fakeGitHub},
	}
	got := Headers(h)
	want := map[string]string{"idempotency-key": "abc", "content-type": "application/json", "x-note": "uses [REDACTED:github_token]"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Headers = %v, want %v", got, want)
	}
}

func TestArgs(t *testing.T) {
	got := Args([]string{"python", "agent.py", "--api-key", "abc", "--token=xyz", "-v", "--model", "gpt", fakeOpenAI})
	want := []string{"python", "agent.py", "--api-key", "[REDACTED:argument]", "--token=[REDACTED:argument]", "-v", "--model", "gpt", "[REDACTED:openai_key]"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Args = %v", got)
	}
}
