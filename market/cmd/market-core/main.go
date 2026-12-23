// Command market-core is the P6-Sm market service entrypoint skeleton.
//
// S0: only role dispatch / version / help. The actual roles (api, engine,
// settler, ai, controller, reconciler, surveillance) are implemented in S1+
// per docs/specs/P6-Sm.md.
package main

import (
	"fmt"
	"io"
	"os"
	"slices"
)

const version = "0.1.0-s0"

var roles = []string{"api", "engine", "settler", "ai", "controller", "reconciler", "surveillance"}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) < 1 {
		usage(stderr)
		return 2
	}
	switch args[0] {
	case "version":
		fmt.Fprintln(stdout, "market-core", version)
		return 0
	case "help", "-h", "--help":
		usage(stdout)
		return 0
	default:
		role := args[0]
		if !slices.Contains(roles, role) {
			fmt.Fprintf(stderr, "unknown role %q\n", role)
			usage(stderr)
			return 2
		}
		fmt.Fprintf(stdout, "market-core role %s: skeleton only (S0); implementation starts in S1\n", role)
		return 0
	}
}

func usage(w io.Writer) {
	fmt.Fprintln(w, "usage: market-core <version|help|api|engine|settler|ai|controller|reconciler|surveillance>")
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}
