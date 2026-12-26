// Command market-core is the P6-Sm market service entrypoint.
//
// Local single-machine multi-process roles: api, engine, settler, controller,
// reconciler (S1e), ai (S2b), surveillance (S2c), strategy (S2d) and relay
// (S4b). Each role
// is an independent OS process sharing PostgreSQL; this is local multi-process
// operation, not multi-machine HA.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"syscall"

	"quantsage/market/internal/roleproc"
)

const version = "0.4.0-s2d"

var roles = []string{"api", "engine", "settler", "ai", "controller", "reconciler", "surveillance", "strategy", "relay"}

var processRoles = map[string]bool{
	"api": true, "engine": true, "settler": true, "ai": true, "controller": true, "reconciler": true,
	"surveillance": true, "strategy": true, "relay": true,
}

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
		if processRoles[role] {
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return roleproc.Run(ctx, role, stdout, stderr)
		}
		fmt.Fprintf(stdout, "market-core role %s: skeleton only (S0); implemented in S2\n", role)
		return 0
	}
}

func usage(w io.Writer) {
	fmt.Fprintln(w, "usage: market-core <version|help|api|engine|settler|ai|controller|reconciler|surveillance|strategy|relay>")
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}
