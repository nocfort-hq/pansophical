// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

// Package adr writes and verifies NOCFort ADR (agent decision record) chains:
// JSON Lines files of hash-chained records signed with Ed25519, or with
// Ed25519 and ML-DSA-87 together (hybrid). The format is
// specified in nocfort-adr/SPEC.md. The package uses only the Go standard
// library and makes no network calls.
package adr

import (
	"encoding/json/jsontext"
	"strings"
)

// Version is the format version this package writes: 0.1. Writers do not
// emit 0.2 until a released verifier accepts it.
const Version = "nocfort-adr/0.1"

// VersionV02 is format version 0.2 (SPEC-0.2-draft.md). Verifiers accept it;
// a chain never mixes it with 0.1.
const VersionV02 = "nocfort-adr/0.2"

func knownVersion(v string) bool { return v == Version || v == VersionV02 }

// Signature algorithms (SPEC section 4).
const (
	// AlgEd25519 is an Ed25519 signature alone.
	AlgEd25519 = "Ed25519"
	// AlgHybrid is an Ed25519 signature followed by an ML-DSA-87 signature
	// over the same input; both must verify.
	AlgHybrid = "Ed25519+ML-DSA-87"
)

// ZeroHash is the prev_hash of the first record in a chain.
var ZeroHash = "sha256:" + strings.Repeat("0", 64)

// Reserved record types (SPEC section 3.3).
const (
	TypeChainStart = "adr.chain.start"
	TypeChainPart  = "adr.chain.part"
	TypeChainEnd   = "adr.chain.end"
	TypeGap        = "adr.gap"
	// TypeErasure is reserved from 0.2: it records that data kept outside
	// the chain was deleted.
	TypeErasure = "adr.erasure"
)

// End reasons for TypeChainEnd.
const (
	EndCompleted         = "completed"
	EndEndedUnexpectedly = "ended_unexpectedly"
)

// DefaultMaxLineBytes is the default per-record size limit.
const DefaultMaxLineBytes = 1 << 20

// maxSafeInt is the largest integer allowed in a record (2^53 - 1).
const maxSafeInt = 1<<53 - 1

// Record is one NOCFort ADR record. Field names and rules follow SPEC section 3.
type Record struct {
	V        string   `json:"v"`
	ID       string   `json:"id"`
	ChainID  string   `json:"chain_id"`
	Seq      int64    `json:"seq"`
	TS       string   `json:"ts"`
	Type     string   `json:"type"`
	Producer Producer `json:"producer"`

	Actor       *Actor         `json:"actor,omitzero"`
	OnBehalfOf  *Identity      `json:"on_behalf_of,omitzero"`
	Tenant      *Tenant        `json:"tenant,omitzero"`
	Action      *Action        `json:"action,omitzero"`
	Decision    *Decision      `json:"decision,omitzero"`
	Context     []ContextItem  `json:"context,omitzero"`
	Blobs       []Blob         `json:"blobs,omitzero"`
	PII         []PIILabel     `json:"pii,omitzero"`
	Correlation *Correlation   `json:"correlation,omitzero"`
	Links       []Link         `json:"links,omitzero"`      // 0.2 only
	Delegation  []Delegate     `json:"delegation,omitzero"` // 0.2 only
	Repro       *Repro         `json:"repro,omitzero"`      // 0.2 only
	Body        jsontext.Value `json:"body,omitzero"`

	PrevHash string `json:"prev_hash"`
	Alg      string `json:"alg"`
	KID      string `json:"kid"`
	Hash     string `json:"hash"`
	Sig      string `json:"sig"`
}

// Producer names the software that wrote a record.
type Producer struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// Actor is who or what performed the action. Verified is false when the ID
// was reported by the app and not proven (always the case in Pansophical).
type Actor struct {
	Type     string `json:"type"`
	ID       string `json:"id"`
	Verified bool   `json:"verified"`
}

// Identity is a principal ID with a verified flag.
type Identity struct {
	ID       string `json:"id"`
	Verified bool   `json:"verified"`
}

// Tenant identifies the tenant and, optionally, the tenant's end customer.
type Tenant struct {
	ID          string `json:"id"`
	EndCustomer string `json:"end_customer,omitzero"`
}

// Action describes what was attempted.
type Action struct {
	Kind            string         `json:"kind"`
	Name            string         `json:"name,omitzero"`
	Target          string         `json:"target,omitzero"`
	ArgsRawHash     string         `json:"args_raw_hash,omitzero"`
	ArgsDecodedHash string         `json:"args_decoded_hash,omitzero"`
	ArgsRedacted    jsontext.Value `json:"args_redacted,omitzero"`
}

// Decision is the outcome recorded for the action. Pansophical writes "observed".
type Decision struct {
	Outcome       string    `json:"outcome"`
	Reason        string    `json:"reason,omitzero"`
	PolicyVersion string    `json:"policy_version,omitzero"`
	PolicyLayer   string    `json:"policy_layer,omitzero"`
	Approver      *Identity `json:"approver,omitzero"`
}

// ContextItem is one thing the agent read before it acted. It carries IDs and
// hashes only; the format has no field for text.
type ContextItem struct {
	SourceType  string     `json:"source_type"`
	SourceID    string     `json:"source_id"`
	ItemID      string     `json:"item_id,omitzero"`
	ContentHash string     `json:"content_hash,omitzero"`
	Trust       string     `json:"trust,omitzero"`
	PII         []PIILabel `json:"pii,omitzero"`
	RetrievedAt string     `json:"retrieved_at,omitzero"`
}

// Blob references a payload stored outside the record by its hash.
type Blob struct {
	Role      string `json:"role"`
	Hash      string `json:"hash"`
	Size      int64  `json:"size"`
	MediaType string `json:"media_type,omitzero"`
}

// PIILabel is a PII type and how many were found. Never the values.
type PIILabel struct {
	Type  string `json:"type"`
	Count int64  `json:"count"`
}

// Correlation links a record to traces and requests.
type Correlation struct {
	TraceID   string `json:"trace_id,omitzero"`
	SpanID    string `json:"span_id,omitzero"`
	ParentID  string `json:"parent_id,omitzero"`
	RequestID string `json:"request_id,omitzero"`
}

// KeyInfo declares a signing key in adr.chain.start and adr.chain.part bodies.
type KeyInfo struct {
	KID       string `json:"kid"`
	Alg       string `json:"alg"`
	PublicKey string `json:"public_key"`
}

type chainStartBody struct {
	Keys []KeyInfo `json:"keys"`
}

type chainPartBody struct {
	Part int64     `json:"part"`
	Keys []KeyInfo `json:"keys"`
}

type chainEndBody struct {
	Records int64  `json:"records"`
	Reason  string `json:"reason"`
}

// GapBody is the body of an adr.gap record.
type GapBody struct {
	Start   string `json:"start"`
	End     string `json:"end"`
	Dropped int64  `json:"dropped"`
	Reason  string `json:"reason"`
}

// Link relations (0.2).
const (
	RelResultOf   = "result_of"
	RelFollows    = "follows"
	RelSupersedes = "supersedes"
)

// Link ties a record to another record in the same chain (0.2).
type Link struct {
	Relation string `json:"relation"`
	ID       string `json:"id"`
	Hash     string `json:"hash"`
}

// Delegate is one step in the chain of authority, from the original
// principal to the acting agent (0.2).
type Delegate struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Verified bool   `json:"verified"`
}

// Repro says how far a step can be replayed (0.2).
type Repro struct {
	Class                  string       `json:"reproducibility_class,omitzero"`
	EngineBuildDigest      string       `json:"engine_build_digest,omitzero"`
	PolicyDigest           string       `json:"policy_digest,omitzero"`
	TokenizerDigest        string       `json:"tokenizer_digest,omitzero"`
	ChatTemplateDigest     string       `json:"chat_template_digest,omitzero"`
	EnvironmentAttestation *Attestation `json:"environment_attestation,omitzero"`
	Model                  *ReproModel  `json:"model,omitzero"`
}

// Attestation names an environment attestation by type and digest.
type Attestation struct {
	Type   string `json:"type"`
	Digest string `json:"digest"`
}

// ReproModel describes a model call (values are strings or integers).
type ReproModel struct {
	ID          string         `json:"id"`
	Params      map[string]any `json:"params,omitzero"`
	RequestHash string         `json:"request_hash,omitzero"`
	BodyHash    string         `json:"body_hash,omitzero"`
}

// Reproducibility classes.
const (
	ReproExact         = "exact"
	ReproReconstructed = "reconstructable"
	ReproNone          = "none"
)

// Erasure methods.
const (
	ErasureDeleted      = "deleted"
	ErasureKeyDestroyed = "key_destroyed"
)

// ErasedItem names deleted bytes by hash.
type ErasedItem struct {
	Hash string `json:"hash"`
	Role string `json:"role"`
}

// ErasureBody is the body of an adr.erasure record (0.2).
type ErasureBody struct {
	Erased     []ErasedItem `json:"erased"`
	Method     string       `json:"method"`
	Reason     string       `json:"reason"`
	RequestRef string       `json:"request_ref,omitzero"`
}
