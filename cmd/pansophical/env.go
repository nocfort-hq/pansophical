// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nocfort-hq/pansophical/internal/scrub"
)

const (
	envTimeout    = 3 * time.Second
	maxHealthSize = 64 << 10
)

// envCommand prints the variables that point an agent at running proxies
// (decision 0006). Nothing is printed to stdout unless every URL worked.
func envCommand(args []string, stdout, stderr io.Writer) int {
	var format, provider, otlp string
	fs := flag.NewFlagSet("env", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&format, "format", "sh", "output format: sh, dotenv or powershell")
	fs.StringVar(&provider, "provider", "", "provider of the one proxy URL given, so nothing is contacted: openai, anthropic or ollama")
	fs.StringVar(&otlp, "otlp", "", "OpenTelemetry endpoint to print, for example http://127.0.0.1:4318 (with --provider)")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if format != "sh" && format != "dotenv" && format != "powershell" {
		errorf(stderr, "env: --format %q: use sh, dotenv or powershell", format)
		return exitUsage
	}
	vars, err := proxyVars(fs.Args(), provider, otlp)
	if err != nil {
		errorf(stderr, "env: %v", err)
		return exitUsage
	}
	var b strings.Builder
	for _, kv := range vars {
		b.WriteString(formatVar(format, kv[0], kv[1]))
	}
	if _, err := io.WriteString(stdout, b.String()); err != nil {
		return 1
	}
	return exitOK
}

func proxyVars(urls []string, provider, otlp string) ([][2]string, error) {
	if len(urls) == 0 {
		return nil, errors.New("give the URL of a running proxy, for example: pansophical env http://127.0.0.1:7080")
	}
	if (provider != "" || otlp != "") && len(urls) != 1 {
		return nil, errors.New("--provider and --otlp describe one proxy; give one URL")
	}
	var vars [][2]string
	seen := map[string]bool{}
	for _, raw := range urls {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "http" || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
			return nil, fmt.Errorf("%q is not a plain http URL of a proxy, like http://127.0.0.1:7080", scrub.String(raw))
		}
		base := strings.TrimRight(u.String(), "/")
		p, otlpURL := provider, otlp
		var routes map[string]string
		if p == "" {
			h, err := fetchHealth(base)
			if err != nil {
				return nil, err
			}
			p, routes = h.Provider, h.Routes
			if h.OTLP != "" {
				_, port, err := net.SplitHostPort(h.OTLP)
				if n, perr := strconv.Atoi(port); err != nil || perr != nil || n <= 0 || n > 65535 {
					return nil, fmt.Errorf("%s/healthz: bad otlp address", base)
				}
				otlpURL = "http://" + net.JoinHostPort(u.Hostname(), port)
			}
		}
		targets := [][2]string{{p, base}}
		if len(routes) > 0 {
			targets = nil
			for _, rn := range slices.Sorted(maps.Keys(routes)) {
				targets = append(targets, [2]string{routes[rn], base + "/" + rn})
			}
		}
		for _, t := range targets {
			name, ok := providerVar[t[0]]
			if !ok {
				return nil, fmt.Errorf("%s: unknown provider %q", base, scrub.String(t[0]))
			}
			if seen[name] {
				return nil, fmt.Errorf("two proxies for %s; an agent can use one per provider", t[0])
			}
			seen[name] = true
			vars = append(vars, [2]string{name, envValue(t[0], t[1])})
		}
		if otlpURL != "" {
			if seen["otlp"] {
				return nil, errors.New("two proxies receive OpenTelemetry traces; an agent sends them to one")
			}
			seen["otlp"] = true
			vars = append(vars,
				[2]string{"OTEL_EXPORTER_OTLP_ENDPOINT", otlpURL},
				[2]string{"OTEL_EXPORTER_OTLP_INSECURE", "true"})
		}
	}
	return vars, nil
}

func fetchHealth(base string) (healthReply, error) {
	var h healthReply
	ctx, cancel := context.WithTimeout(context.Background(), envTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/healthz", nil)
	if err != nil {
		return h, fmt.Errorf("%s: %w", base, err)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return h, fmt.Errorf("cannot reach the proxy at %s: %w", base, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxHealthSize+1))
	if err != nil {
		return h, fmt.Errorf("%s/healthz: %w", base, err)
	}
	if resp.StatusCode != http.StatusOK || len(data) > maxHealthSize {
		return h, fmt.Errorf("%s/healthz answered %d; is a Pansophical proxy running there?", base, resp.StatusCode)
	}
	if err := json.Unmarshal(data, &h); err != nil || h.Provider == "" {
		return h, fmt.Errorf("%s/healthz is not a Pansophical proxy's reply", base)
	}
	return h, nil
}

// formatVar writes one variable, quoted for the chosen format.
func formatVar(format, name, value string) string {
	switch format {
	case "powershell":
		return "$env:" + name + " = '" + strings.ReplaceAll(value, "'", "''") + "'\n"
	case "dotenv":
		r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "$", `\$`)
		return name + `="` + r.Replace(value) + "\"\n"
	default:
		return "export " + name + "='" + strings.ReplaceAll(value, "'", `'\''`) + "'\n"
	}
}
