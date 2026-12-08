package ops

// The docs are the human rendering of the registry (ADR-0025) — this
// gate makes "update in the same train" mechanical (#1012): every
// generated inventory line must appear in CLI-Reference, and every
// noun_verb tool must have its section in MCP-Tools-Reference. The wiki
// lives in its own repo (tibrezus/harmostes.wiki), so the check runs
// against a checkout: CI clones it (env: HARMOSTES_WIKI_DIR); locally a
// sibling clone is picked up by convention. Absent checkout skips —
// loudly — because CI always provides one.

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// headings collects the exact "## <name>" section names of a docs page
// — the drift gate matches headings exactly, not as substrings: a tool
// section renamed to a superstring of its old name must still go red.
func headings(t *testing.T, path string) map[string]bool {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("%s unreadable: %v", path, err)
	}
	defer func() { _ = f.Close() }()
	out := map[string]bool{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "## ") {
			out[strings.TrimSpace(line[3:])] = true
		}
	}
	return out
}

func TestDocsTrackRegistry(t *testing.T) {
	wiki := os.Getenv("HARMOSTES_WIKI_DIR")
	if wiki == "" {
		// sibling of the repo root: <repo>/../harmostes.wiki
		candidate := filepath.Join("..", "..", "..", "harmostes.wiki")
		if st, err := os.Stat(filepath.Join(candidate, "CLI-Reference.md")); err == nil && !st.IsDir() {
			wiki = candidate
		}
	}
	if wiki == "" {
		t.Skip("wiki checkout not found (HARMOSTES_WIKI_DIR or <repo>/../harmostes.wiki) — the drift gate runs where CI clones the wiki")
	}

	// the generated command inventory, verbatim — one exact line each
	cliLines := map[string]bool{}
	cliRef, err := os.Open(filepath.Join(wiki, "CLI-Reference.md"))
	if err != nil {
		t.Fatalf("CLI-Reference.md unreadable in %s: %v", wiki, err)
	}
	sc := bufio.NewScanner(cliRef)
	for sc.Scan() {
		cliLines[strings.TrimSpace(sc.Text())] = true
	}
	_ = cliRef.Close()
	for _, line := range HelpLines() {
		if !cliLines[line] {
			t.Errorf("CLI-Reference.md lost the generated inventory line %q — the docs render the registry; restore it (ADR-0025)", line)
		}
	}
	// one tool, one section — exact heading match
	mcpHeads := headings(t, filepath.Join(wiki, "MCP-Tools-Reference.md"))
	for _, c := range Capabilities() {
		if !mcpHeads[c.MCPTool()] {
			t.Errorf("MCP-Tools-Reference.md lost the section %q — one tool, one section (ADR-0025)", c.MCPTool())
		}
	}
}
