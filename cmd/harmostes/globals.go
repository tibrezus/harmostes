package main

import (
	"flag"
	"io"

	"github.com/tibrezus/harmostes/internal/ops"
)

// globals carries the flags every command shares. Registered into each
// subcommand's FlagSet so `harmostes attempt list -n x` parses naturally;
// one set per command keeps flag errors attributable.
type globals struct {
	namespace  string
	context    string
	kubeconfig string
	output     string
}

func registerFlags(fs *flag.FlagSet, g *globals) {
	fs.StringVar(&g.namespace, "namespace", "", "namespace to operate in (default: kubeconfig context)")
	fs.StringVar(&g.namespace, "n", "", "namespace to operate in (default: kubeconfig context)")
	fs.StringVar(&g.context, "context", "", "kubeconfig context (default: current)")
	fs.StringVar(&g.kubeconfig, "kubeconfig", "", "kubeconfig path (default: $KUBECONFIG / ~/.kube/config)")
	fs.StringVar(&g.output, "output", "table", "output format: table | json")
	fs.StringVar(&g.output, "o", "table", "output format: table | json")
}

// buildCore constructs the ops core from the parsed globals.
func buildCore(g globals, newCore coreFactory) (*ops.Core, error) {
	return newCore(ops.Config{
		Kubeconfig: g.kubeconfig,
		Context:    g.context,
		Namespace:  g.namespace,
	})
}

// usageError prints a usage message and returns the usage exit code.
func usageError(stderr io.Writer, usage string, format string, a ...any) int {
	sayf(stderr, format, a...)
	sayln(stderr, "")
	sayln(stderr, usage)
	return 2
}
