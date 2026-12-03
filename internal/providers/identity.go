// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package providers

import "encoding/json/jsontext"

// Identity sources read from request bodies (decision 0006).
const (
	SourceSafetyIdentifier = "openai.safety_identifier"
	SourceUser             = "openai.user"
	SourceMetadataUserID   = "metadata.user_id"
)

// Reported is an identity the app sent with a request. It is never verified.
type Reported struct {
	Source string
	ID     string
}

// identityFields is inlined into request types. Values are kept raw so a
// field of an unexpected type cannot spoil the rest of the parse.
type identityFields struct {
	SafetyIdentifier jsontext.Value `json:"safety_identifier"`
	User             jsontext.Value `json:"user"`
	Metadata         jsontext.Value `json:"metadata"`
}

// reported lists the identities found, in priority order.
func (f identityFields) reported(openAI bool) []Reported {
	var out []Reported
	add := func(source string, v jsontext.Value) {
		var s string
		if unmarshal(v, &s) && s != "" {
			out = append(out, Reported{Source: source, ID: s})
		}
	}
	if openAI {
		add(SourceSafetyIdentifier, f.SafetyIdentifier)
		add(SourceUser, f.User)
	}
	var md struct {
		UserID jsontext.Value `json:"user_id"`
	}
	if unmarshal(f.Metadata, &md) {
		add(SourceMetadataUserID, md.UserID)
	}
	return out
}
