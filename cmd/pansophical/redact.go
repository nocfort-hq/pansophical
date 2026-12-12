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
	pii, config string
}

func (r *redactFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&r.pii, "redact-pii", "", "also mask these kinds of personal data in what is recorded: "+strings.Join(scrub.PIIKinds(), ", ")+", or all (comma separated; also $PANSOPHICAL_REDACT_PII)")
	fs.StringVar(&r.config, "redact-config", "", "YAML file with your own patterns and JSON field names to mask (also $PANSOPHICAL_REDACT_CONFIG); see docs/redaction.md")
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
	rules, err := scrub.Compile(cfg, strings.Split(pii, ","))
	if err != nil {
		return fmt.Errorf("redaction: %w", err)
	}
	scrub.SetRules(rules)
	if rules != nil {
		errorf(stderr, "redacting also: %s", rules.Active())
	}
	return nil
}
