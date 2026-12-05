// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json/v2"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/nocfort-hq/pansophical/internal/session"
)

// statusCommand lists what is recording on this machine now (decision note
// 0013). It reads each session's lock and status.json; it never changes or
// stops a recording and makes no network call.
func statusCommand(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(stderr)
	out := fs.String("out", "", "folder for recordings (default $PANSOPHICAL_OUT or ~/.pansophical/sessions)")
	asJSON := fs.Bool("json", false, "print the result as JSON")
	watch := fs.Bool("watch", false, "redraw every 2 seconds until Ctrl-C")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return exitUsage
	}
	if *asJSON && *watch {
		errorf(stderr, "status: use --json or --watch, not both")
		return exitUsage
	}
	dir, err := outDir(*out)
	if err != nil {
		errorf(stderr, "status: %v", err)
		return exitUsage
	}
	if !*watch {
		return printStatus(stdout, stderr, dir, *asJSON, time.Now())
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	t := time.NewTicker(session.DefaultStatusEvery)
	defer t.Stop()
	for {
		_, _ = fmt.Fprint(stdout, "\033[H\033[2J")
		if code := printStatus(stdout, stderr, dir, false, time.Now()); code != exitOK {
			return code
		}
		_, _ = fmt.Fprintln(stdout, "\nRefreshing every 2 seconds. Ctrl-C to stop.")
		select {
		case <-ctx.Done():
			return exitOK
		case <-t.C:
		}
	}
}

// statusRow is one line of `pansophical status --json`.
type statusRow struct {
	Name       string    `json:"name"`
	State      string    `json:"state"`
	Mode       string    `json:"mode,omitempty"`
	Agent      string    `json:"agent,omitempty"`
	Command    string    `json:"command,omitempty"`
	PID        int       `json:"pid,omitempty"`
	Listen     string    `json:"listen,omitempty"`
	Started    time.Time `json:"started,omitzero"`
	Updated    time.Time `json:"updated,omitzero"`
	Records    int64     `json:"records"`
	Bytes      int64     `json:"bytes"`
	QueueUsed  int64     `json:"queue_used"`
	QueueLimit int64     `json:"queue_limit"`
	Dropped    int64     `json:"dropped"`
	Encrypted  bool      `json:"encrypted"`
	// Stale: the status file is older than it should be for a running
	// session (the writer may be stuck).
	Stale bool `json:"stale,omitempty"`
}

func statusRows(dir string, now time.Time) ([]statusRow, error) {
	live, err := session.ListLive(dir)
	if err != nil {
		return nil, err //nolint:wrapcheck // descriptive
	}
	rows := make([]statusRow, 0, len(live))
	for _, l := range live {
		r := statusRow{Name: l.Name, State: "running"}
		if l.State == session.Stopped {
			r.State = "stopped, not sealed"
		}
		if l.HasStatus {
			st := l.Status
			r.Mode, r.Agent, r.Command, r.PID, r.Listen = st.Mode, st.Agent, st.Command, st.PID, st.Listen
			r.Started, r.Updated = st.Started, st.Updated
			r.Records, r.Bytes, r.QueueUsed, r.QueueLimit, r.Dropped, r.Encrypted = st.Records, st.Bytes, st.QueueUsed, st.QueueLimit, st.Dropped, st.Encrypted
			r.Stale = l.State == session.Running && now.Sub(st.Updated) > 5*session.DefaultStatusEvery
		}
		rows = append(rows, r)
	}
	return rows, nil
}

func printStatus(stdout, stderr io.Writer, dir string, asJSON bool, now time.Time) int {
	rows, err := statusRows(dir, now)
	if err != nil {
		errorf(stderr, "status: %v", err)
		return exitUsage
	}
	if asJSON {
		b, err := json.Marshal(struct {
			Status     int         `json:"status"`
			Out        string      `json:"out"`
			Recordings []statusRow `json:"recordings"`
		}{session.StatusVersion, dir, rows}, json.Deterministic(true))
		if err == nil {
			_, err = fmt.Fprintf(stdout, "%s\n", b)
		}
		return boolCode(err == nil)
	}
	if len(rows) == 0 {
		_, err := fmt.Fprintf(stdout, "nothing is recording in %s\n", dir)
		return boolCode(err == nil)
	}
	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "NAME\tSTATE\tMODE\tAGENT\tPID\tLISTEN\tSTARTED (UTC)\tEVENTS\tSIZE\tQUEUE\tDROPPED\tENCRYPTED")
	var stopped []string
	for _, r := range rows {
		state := r.State
		if r.Stale {
			state += " (no update for " + now.Sub(r.Updated).Round(time.Second).String() + ")"
		}
		if r.State != "running" {
			stopped = append(stopped, r.Name)
		}
		started, pid, queue, enc := "-", "-", "-", "no"
		if !r.Started.IsZero() {
			started = r.Started.UTC().Format(time.DateTime)
		}
		if r.PID != 0 {
			pid = fmt.Sprint(r.PID)
		}
		if r.QueueLimit > 0 {
			queue = fmt.Sprintf("%d/%d", r.QueueUsed, r.QueueLimit)
		}
		if r.Encrypted {
			enc = "yes"
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%d\t%s\t%s\t%d\t%s\n",
			r.Name, state, dash(r.Mode), dash(r.Agent), pid, dash(r.Listen), started, r.Records, humanBytes(r.Bytes), queue, r.Dropped, enc)
	}
	if err := tw.Flush(); err != nil {
		return exitUsage
	}
	for _, name := range stopped {
		_, _ = fmt.Fprintf(stdout, "%s stopped without being sealed. Seal it with: pansophical seal %s\n", name, name)
	}
	return exitOK
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// humanBytes prints n in powers of 1024, as the size flags read them.
func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit && exp < 4; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTP"[exp])
}
