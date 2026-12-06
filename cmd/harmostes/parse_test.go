package main

import (
	"flag"
	"testing"
	"time"
)

func TestParseInterleaved(t *testing.T) {
	fs := flag.NewFlagSet("x", flag.ContinueOnError)
	var n, o string
	var timeout time.Duration
	fs.StringVar(&n, "n", "", "")
	fs.StringVar(&o, "o", "", "")
	fs.DurationVar(&timeout, "timeout", 0, "")

	pos, err := parseInterleaved(fs, []string{"att-x", "--timeout", "2s", "-n", "fleet", "run-1", "-o", "json"})
	if err != nil {
		t.Fatal(err)
	}
	if len(pos) != 2 || pos[0] != "att-x" || pos[1] != "run-1" {
		t.Fatalf("positionals: %+v", pos)
	}
	if n != "fleet" || o != "json" || timeout != 2*time.Second {
		t.Fatalf("flags after positionals lost: n=%q o=%q timeout=%d", n, o, timeout)
	}
}
