// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

// Command nocfort-adr creates signing keys for, and verifies, NOCFort ADR
// record chains. It works fully offline.
//
//	nocfort-adr keygen [--out NAME] [--alg hybrid|ed25519]
//	nocfort-adr verify [--key FILE]... [--json] [--max-line-bytes N] FILE...
//
// verify exit codes: 0 intact, sealed and signed by a trusted key; 1 tampered
// or malformed; 2 usage or file error; 3 intact but with warnings (unsealed,
// gaps, or no trusted key given).
package main

import (
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/nocfort-hq/pansophical/nocfort-adr/adr"
)

// version is set at build time (-X main.version=...).
var version = "dev"

const (
	exitOK       = 0
	exitInvalid  = 1
	exitUsage    = 2
	exitWarnings = 3
)

const usage = `usage:
  nocfort-adr keygen [--out NAME] [--alg hybrid|ed25519]
                                      write NAME.key (private, 0600) and NAME.pub;
                                      hybrid (default) adds a post-quantum ML-DSA-87 key
  nocfort-adr verify [--key FILE]... [--json] FILE...
                                      verify a chain; give parts in order
  nocfort-adr version
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprint(stderr, usage)
		return exitUsage
	}
	switch args[0] {
	case "keygen":
		return keygen(args[1:], stdout, stderr)
	case "verify":
		return verify(args[1:], stdout, stderr)
	case "version", "--version":
		// The tool writes no records, so it names the format versions it reads.
		if _, err := fmt.Fprintf(stdout, "nocfort-adr %s (reads %s and %s)\n", version, adr.Version, adr.VersionV02); err != nil {
			return exitUsage
		}
		return exitOK
	case "help", "-h", "--help":
		_, _ = fmt.Fprint(stdout, usage)
		return exitOK
	default:
		_, _ = fmt.Fprintf(stderr, "unknown command %q\n%s", args[0], usage)
		return exitUsage
	}
}

func keygen(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("keygen", flag.ContinueOnError)
	fs.SetOutput(stderr)
	out := fs.String("out", "nocfort-adr", "base name for NAME.key and NAME.pub")
	alg := fs.String("alg", "hybrid", "hybrid (Ed25519 + ML-DSA-87, post-quantum) or ed25519")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 || (*alg != "hybrid" && *alg != "ed25519") {
		_, _ = fmt.Fprint(stderr, usage)
		return exitUsage
	}
	var priv adr.PrivateKey
	var err error
	if *alg == "hybrid" {
		priv, err = adr.GenerateHybridKey()
	} else {
		_, priv.Ed25519, err = adr.GenerateKey(rand.Reader)
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "nocfort-adr:", err)
		return exitUsage
	}
	if err := adr.WriteKeyPair(*out+".key", *out+".pub", priv); err != nil {
		_, _ = fmt.Fprintln(stderr, "nocfort-adr:", err)
		return exitUsage
	}
	_, err = fmt.Fprintf(stdout, "wrote %s.key (keep private) and %s.pub\nkey id: %s\n", *out, *out, priv.Public().KeyID())
	if err != nil {
		return exitUsage
	}
	return exitOK
}

type keyFiles []string

func (k *keyFiles) String() string     { return strings.Join(*k, ",") }
func (k *keyFiles) Set(v string) error { *k = append(*k, v); return nil }

func verify(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var keys keyFiles
	fs.Var(&keys, "key", "trusted public key file (PEM); repeat for several keys")
	asJSON := fs.Bool("json", false, "print the report as JSON")
	maxLine := fs.Int("max-line-bytes", adr.DefaultMaxLineBytes, "largest record accepted, in bytes")
	if err := fs.Parse(args); err != nil {
		_, _ = fmt.Fprint(stderr, usage)
		return exitUsage
	}
	if fs.NArg() == 0 {
		_, _ = fmt.Fprint(stderr, "nocfort-adr verify: give at least one file\n"+usage)
		return exitUsage
	}
	trusted := map[string]adr.PublicKey{}
	for _, path := range keys {
		pub, err := adr.ReadPublicKeyFile(path)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, "nocfort-adr:", err)
			return exitUsage
		}
		trusted[pub.KeyID()] = pub
	}
	rep, err := adr.VerifyFiles(fs.Args(), adr.VerifyOptions{TrustedKeys: trusted, MaxLineBytes: *maxLine})
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "nocfort-adr:", err)
		return exitUsage
	}
	if *asJSON {
		err = json.MarshalWrite(stdout, rep, json.Deterministic(true))
		if err == nil {
			_, err = fmt.Fprintln(stdout)
		}
	} else {
		err = printReport(stdout, rep, len(trusted) > 0)
	}
	if err != nil {
		return exitUsage
	}
	switch {
	case !rep.Intact():
		return exitInvalid
	case !rep.Clean():
		return exitWarnings
	default:
		return exitOK
	}
}

func printReport(w io.Writer, r *adr.Report, haveKeys bool) error {
	var b strings.Builder
	switch {
	case !r.Intact():
		b.WriteString("FAILED: the chain is not intact\n")
	case !r.Clean():
		b.WriteString("INTACT, WITH WARNINGS\n")
	default:
		b.WriteString("VERIFIED: intact, sealed, signed by a trusted key\n")
	}
	fmt.Fprintf(&b, "chain:    %s\n", orNone(r.ChainID))
	fmt.Fprintf(&b, "records:  %d (seq %d-%d) in %d part(s)\n", r.Records, r.FirstSeq, r.LastSeq, r.Parts)
	sealed := "no"
	if r.Sealed {
		sealed = "yes (" + r.EndReason + ")"
	}
	fmt.Fprintf(&b, "sealed:   %s\n", sealed)
	source := "trusted key given with --key"
	if !haveKeys {
		source = "keys declared in the file (not trusted)"
	}
	fmt.Fprintf(&b, "signed by: %s, %s\n", orNone(strings.Join(r.Signers, ", ")), source)
	fmt.Fprintf(&b, "producer: %s\n", orNone(strings.Join(r.Producers, ", ")))
	if len(r.Erasures) > 0 {
		b.WriteString("erasures (data outside the chain was deleted; the chain is unaffected):\n")
		for _, e := range r.Erasures {
			fmt.Fprintf(&b, "  seq %d: %d item(s), %s, %s\n", e.Seq, e.Count, e.Method, e.Reason)
		}
	}
	if len(r.Problems) > 0 {
		b.WriteString("problems:\n")
		for _, f := range r.Problems {
			b.WriteString("  " + f.String() + "\n")
		}
	}
	if len(r.Warnings) > 0 {
		b.WriteString("warnings:\n")
		for _, f := range r.Warnings {
			b.WriteString("  " + f.String() + "\n")
		}
	}
	_, err := io.WriteString(w, b.String())
	if err != nil {
		return errors.New("write report")
	}
	return nil
}

func orNone(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}
