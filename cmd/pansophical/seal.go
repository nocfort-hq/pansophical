// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"github.com/nocfort-hq/pansophical/internal/session"
	"github.com/nocfort-hq/pansophical/internal/vault"
	"github.com/nocfort-hq/pansophical/nocfort-adr/adr"
)

// Limits for sealing crashed sessions when a command starts (decision
// note 0010): a huge or hostile recordings folder cannot slow every start.
const (
	sealScanSessions = 200
	sealScanTime     = 2 * time.Second
)

// recording is an open session plus the background sealing of sessions
// that an earlier, crashed run left behind in the same folder.
type recording struct {
	*session.Session
	sealing chan struct{}
	// queueSize and queueBytes size the recorder's queue (--queue-size,
	// --queue-memory).
	queueSize  int
	queueBytes int64
}

// waitSealing waits for the background sealing to finish, so its messages
// are not cut off when the command exits. It is bounded by the scan limits
// and the size of the sessions found.
func (r *recording) waitSealing() {
	if r != nil && r.sealing != nil {
		<-r.sealing
	}
}

// startSealing seals, in the background, the sessions in out whose writer
// died. It never delays the caller.
func startSealing(out string, signer adr.Signer, noReport bool, stderr io.Writer) chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		keys, _ := decryptionKeys(nil) // an encrypted session needs its recording key here
		opts := session.SealOptions{
			Signer:   signer,
			Producer: adr.Producer{Name: "pansophical", Version: version},
			Keys:     keys,
		}
		session.SealAbandoned(out, opts, sealScanSessions, time.Now().Add(sealScanTime), func(name string, res session.SealResult, err error) {
			reportSeal(filepath.Join(out, name), res, err, noReport, stderr)
		})
	}()
	return done
}

func reportSeal(dir string, res session.SealResult, err error, noReport bool, stderr io.Writer) {
	name := filepath.Base(dir)
	switch {
	case errors.Is(err, session.ErrNeedKey), errors.Is(err, vault.ErrWrongKey):
		errorf(stderr, "%s ended unexpectedly; seal it where recording.key is: pansophical seal %s", name, name)
	case errors.Is(err, session.ErrNoLock):
		// Its lock file went away while we looked: another process sealed it.
	case err != nil:
		errorf(stderr, "warning: could not seal %s, which ended unexpectedly (will retry on the next start): %v", name, err)
	case res.AlreadySealed:
	default:
		errorf(stderr, "sealed %s: ended unexpectedly after record %d%s", name, res.LastSeq, tornNote(res.TornBytes))
		autoReport(dir, noReport, stderr)
	}
}

func tornNote(n int64) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf(" (%d bytes of an unfinished record left as they were)", n)
}

// sealCommand is `pansophical seal SESSION`: it seals one session that
// ended unexpectedly, by hand.
func sealCommand(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("seal", flag.ContinueOnError)
	fs.SetOutput(stderr)
	out := fs.String("out", "", "folder for recordings (default $PANSOPHICAL_OUT or ~/.pansophical/sessions)")
	key := fs.String("key", "", "private signing key for the closing records, PEM (default ~/.pansophical/keys/default.key)")
	var decryptKey listFlag
	fs.Var(&decryptKey, "decrypt-key", decryptKeyHelp)
	force := fs.Bool("force", false, "seal a session that has no lock file; only when nothing is still writing to it")
	noReport := fs.Bool("no-report", false, "do not write the report afterwards")
	if err := fs.Parse(args); err != nil || fs.NArg() != 1 {
		_, _ = fmt.Fprintln(stderr, "usage: pansophical seal [--out DIR] [--key FILE] [--decrypt-key FILE] [--force] [--no-report] SESSION")
		return exitUsage
	}
	dir, err := sessionDir(fs.Arg(0), *out)
	if err != nil {
		errorf(stderr, "seal: %v", err)
		return exitUsage
	}
	signer, err := loadSigner(*key, stderr)
	if err != nil {
		errorf(stderr, "seal: %v", err)
		return exitUsage
	}
	var priv *vault.PrivateKey
	if _, enc, err := session.IsEncrypted(dir); err != nil {
		errorf(stderr, "seal: %v", err)
		return exitInvalid
	} else if enc {
		if priv, err = decryptionKeyFor(decryptKey, dir); err != nil {
			errorf(stderr, "seal: %v", err)
			return exitUsage
		}
	}
	res, err := session.Seal(dir, session.SealOptions{
		Signer:   signer,
		Producer: adr.Producer{Name: "pansophical", Version: version},
		Decrypt:  priv,
		Force:    *force,
	})
	name := filepath.Base(dir)
	switch {
	case errors.Is(err, session.ErrNeedKey), errors.Is(err, vault.ErrWrongKey):
		errorf(stderr, "seal: %v", err)
		return exitUsage
	case errors.Is(err, session.ErrLive):
		errorf(stderr, "seal: %s is still being recorded (or sealed) by another process", name)
		return exitInvalid
	case errors.Is(err, session.ErrNoLock):
		errorf(stderr, "seal: %s has no lock file, so Pansophical cannot tell whether it is still recording. If nothing is writing to it, run again with --force", name)
		return exitInvalid
	case err != nil:
		errorf(stderr, "seal: %v", err)
		return exitInvalid
	case res.AlreadySealed:
		_, err = fmt.Fprintf(stdout, "%s is already sealed; nothing to do\n", name)
	default:
		_, err = fmt.Fprintf(stdout, "sealed %s: ended unexpectedly after record %d%s\n", name, res.LastSeq, tornNote(res.TornBytes))
		autoReport(dir, *noReport, stderr)
	}
	return boolCode(err == nil)
}
