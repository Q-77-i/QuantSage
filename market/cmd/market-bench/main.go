// Command market-bench is the P6-Sm S3a benchmark tool (SPEC §7.5).
//
// Subcommands: seed, load http, load ws, micro, replay, monitor, summarize,
// cleanup. Results, seed files (tokens / DSNs) and raw data belong in the
// private docs/private/Pn-n/P6-Sm/baseline/ tree and are never committed.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"quantsage/market/internal/bench"
)

const version = "0.4.0-s3a"

func usage(w io.Writer) {
	fmt.Fprintln(w, "usage: market-bench <seed|load http|load ws|micro|replay|monitor|summarize|cleanup|version>")
	fmt.Fprintln(w, "  seed        create a fresh benchmark database, market, accounts and AI population")
	fmt.Fprintln(w, "  load http   HTTP load generator (orders, cancels, reads; closed or open loop)")
	fmt.Fprintln(w, "  load ws     WebSocket subscriber / fanout latency measurement")
	fmt.Fprintln(w, "  micro       in-memory engine microbenchmark")
	fmt.Fprintln(w, "  replay      snapshot + journal replay recovery timing (memory or pg)")
	fmt.Fprintln(w, "  monitor     host / process / PostgreSQL CSV sampler")
	fmt.Fprintln(w, "  summarize   SLO evaluation, saturation and capacity formula from runs/")
	fmt.Fprintln(w, "  cleanup     drop the temporary database created by seed")
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) < 1 {
		usage(stderr)
		return 2
	}
	ctx := context.Background()
	switch args[0] {
	case "version":
		fmt.Fprintln(stdout, "market-bench", version)
		return 0
	case "help", "-h", "--help":
		usage(stdout)
		return 0
	case "seed":
		return bench.RunSeed(ctx, args[1:], stdout, stderr)
	case "load":
		if len(args) < 2 {
			usage(stderr)
			return 2
		}
		switch args[1] {
		case "http":
			return bench.RunLoadHTTP(ctx, args[2:], stdout, stderr)
		case "ws":
			return bench.RunLoadWS(ctx, args[2:], stdout, stderr)
		default:
			fmt.Fprintf(stderr, "unknown load subcommand %q\n", args[1])
			usage(stderr)
			return 2
		}
	case "micro":
		return bench.RunMicro(ctx, args[1:], stdout, stderr)
	case "replay":
		return bench.RunReplay(ctx, args[1:], stdout, stderr)
	case "monitor":
		mctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
		defer stop()
		return bench.RunMonitor(mctx, args[1:], stdout, stderr)
	case "summarize":
		return bench.RunSummarize(ctx, args[1:], stdout, stderr)
	case "cleanup":
		return bench.RunCleanup(ctx, args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "unknown subcommand %q\n", args[0])
		usage(stderr)
		return 2
	}
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}
