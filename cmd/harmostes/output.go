package main

// JSON output: the surface contract rendered. Agents and scripts consume
// exactly the structs the MCP tools serve — one ops core, no drift.

import (
	"encoding/json"
	"fmt"
	"io"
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
		return fail(w, err) // w here is stdout — error paths return nonzero anyway
	}
	sayln(w, string(out))
	return 0
}
