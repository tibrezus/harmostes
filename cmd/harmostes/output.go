package main

// JSON output: the surface contract rendered. Agents and scripts consume
// exactly the structs the MCP tools serve — one ops core, no drift.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/tibrezus/harmostes/internal/ops"
)

// say/sayf/sayln write command output with the write error ignored
// EXPLICITLY (house rule): a CLI writing tables/help to a closed pipe
// must not invent a second failure mode — SIGPIPE already handles the
// human case, and agents consume exit codes, not lost-tail stderr.
func say(w io.Writer, s string)                 { _, _ = fmt.Fprint(w, s) }
func sayln(w io.Writer, s string)               { _, _ = fmt.Fprintln(w, s) }
func sayf(w io.Writer, format string, a ...any) { _, _ = fmt.Fprintf(w, format, a...) }

func printJSON(w io.Writer, v any) int {
	out, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		_, _ = fmt.Fprintln(w, string(out)) // unreachable for plain structs; never mask the marshal error silently
		return 1
	}
	sayln(w, string(out))
	return 0
}

// fail prints an error, translating not-found to a clean message.
func fail(stderr io.Writer, err error) int {
	if errors.Is(err, ops.ErrNotFound) {
		sayf(stderr, "%s\n", err)
		return 1
	}
	sayf(stderr, "error: %v\n", err)
	return 1
}
