// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/nocfort-hq/pansophical/internal/scrub"
)

// redactFlags switch on PII and custom redaction of recorded payloads. Secrets
// (keys, tokens, auth headers) are always removed; this is for the rest.
type redactFlags struct {
	pii, config                 string
	model, modelLabels, modelID string
	modelRemote                 bool
}

func (r *redactFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&r.pii, "redact-pii", "", "also mask these kinds of personal data in what is recorded: "+strings.Join(scrub.PIIKinds(), ", ")+", or all (comma separated; also $PANSOPHICAL_REDACT_PII)")
	fs.StringVar(&r.config, "redact-config", "", "YAML file with your own patterns and JSON field names to mask (also $PANSOPHICAL_REDACT_CONFIG); see docs/redaction.md")
	fs.StringVar(&r.model, "redact-model", "", "URL of a local detector service (a model such as GLiNER-PII) that names personal data in what is recorded, for example http://127.0.0.1:8787 (also $PANSOPHICAL_REDACT_MODEL)")
	fs.StringVar(&r.modelLabels, "redact-model-labels", "", "only mask these labels from the detector, comma separated (default: all it returns)")
	fs.StringVar(&r.modelID, "redact-model-sha256", "", "refuse to start unless the detector reports this model hash")
	fs.BoolVar(&r.modelRemote, "redact-model-remote", false, "allow a detector that is not on this machine; recorded text is sent to it")
}

// apply compiles the rules and switches them on for this process. Errors are
// ready to print after the command name.
func (r redactFlags) apply(stderr io.Writer) error {
	pii, config := r.pii, r.config
	if pii == "" {
		pii = os.Getenv("PANSOPHICAL_REDACT_PII")
	}
	if config == "" {
		config = os.Getenv("PANSOPHICAL_REDACT_CONFIG")
	}
	var cfg scrub.Config
	if config != "" {
		var err error
		if cfg, err = scrub.LoadConfig(config); err != nil {
			return fmt.Errorf("--redact-config: %w", err)
		}
	}
	m := cfg.Model
	if v := firstNonEmpty(r.model, os.Getenv("PANSOPHICAL_REDACT_MODEL")); v != "" {
		m.URL = v
	}
	if r.modelLabels != "" {
		m.Labels = strings.Split(r.modelLabels, ",")
	}
	if r.modelID != "" {
		m.SHA256 = r.modelID
	}
	if r.modelRemote {
		m.AllowRemote = true
	}
	var det *scrub.Detector
	if m.URL != "" {
		var err error
		if det, err = scrub.NewDetector(m.URL, m.Labels, m.AllowRemote, m.SHA256); err != nil {
			return fmt.Errorf("--redact-model: %w", err)
		}
		det.OnError = func(err error) {
			errorf(stderr, "warning: the redaction model failed (%v); recorded content is replaced by [REDACTED:detector_error] until it answers again", err)
		}
		if det.Info().SHA256 == "" {
			errorf(stderr, "warning: the detector does not report a model hash, so which model masked this recording cannot be checked; pass --redact-model-sha256 once it does")
		}
	}
	rules, err := scrub.Compile(cfg, strings.Split(pii, ","), det)
	if err != nil {
		return fmt.Errorf("redaction: %w", err)
	}
	scrub.SetRules(rules)
	if rules != nil {
		errorf(stderr, "redacting also: %s", rules.Active())
	}
	return nil
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
