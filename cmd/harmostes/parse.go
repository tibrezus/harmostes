package main

import (
	"flag"
	"strings"
)

// parseInterleaved parses flags and positionals in any order — Go's
// flag.FlagSet stops at the first positional, but operators (and agents)
// naturally write `attempt wait <name> --timeout 2s`. Each outer step
// consumes either one positional or the leading run of flags; the same
// FlagSet re-parses the remainder (already-set flags keep their values).
func parseInterleaved(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for len(args) > 0 {
		if args[0] == "--" {
			positional = append(positional, args[1:]...)
			break
		}
		if args[0] != "-" && strings.HasPrefix(args[0], "-") {
			// one flag run: Parse consumes it and stops at the next
			// positional; continue after that.
			if err := fs.Parse(args); err != nil {
				return nil, err
			}
			args = fs.Args()
			continue
		}
		positional = append(positional, args[0])
		args = args[1:]
	}
	return positional, nil
}
