// Command market-core is the P6-Sm market service entrypoint.
//
// S1e supports local single-machine multi-process roles: api, engine, settler,
// controller and reconciler. Each role is an independent OS process sharing
// PostgreSQL; this is local multi-process operation, not multi-machine HA.
// ai and surveillance remain skeletons until S2.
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

const version = "0.1.0-s1e"

var roles = []string{"api", "engine", "settler", "ai", "controller", "reconciler", "surveillance"}

var processRoles = map[string]bool{
	"api": true, "engine": true, "settler": true, "controller": true, "reconciler": true,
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
	fmt.Fprintln(w, "usage: market-core <version|help|api|engine|settler|ai|controller|reconciler|surveillance>")
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}
