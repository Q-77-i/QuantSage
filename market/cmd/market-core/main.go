// Command market-core is the P6-Sm market service entrypoint.
//
// S0: role dispatch / version / help skeleton.
// S1d: the api role serves the login-gated HTTP / WebSocket API per SPEC
// §5.6 / §6 using PostgreSQL, the existing public.users JWT contract and an
// in-process LocalWorker for engine / settlement draining. The other roles
// remain skeletons until S1e splits them into separate processes.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"quantsage/market/internal/httpapi"
	"quantsage/market/internal/marketpg"
)

const version = "0.1.0-s1d"

var roles = []string{"api", "engine", "settler", "ai", "controller", "reconciler", "surveillance"}

func splitEnv(name, fallback string) []string {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		raw = fallback
	}
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func envInt(name string, fallback int) int {
	v := strings.TrimSpace(os.Getenv(name))
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return fallback
	}
	return n
}

func envDurationMS(name string, fallback time.Duration) time.Duration {
	v := strings.TrimSpace(os.Getenv(name))
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return fallback
	}
	return time.Duration(n) * time.Millisecond
}

func runAPI(ctx context.Context, stdout, stderr io.Writer) int {
	dsn := strings.TrimSpace(os.Getenv("MARKET_DATABASE_URL"))
	if dsn == "" {
		fmt.Fprintln(stderr, "MARKET_DATABASE_URL is required for the api role")
		return 2
	}
	secret := os.Getenv("JWT_SECRET")
	if len(secret) < 32 {
		fmt.Fprintln(stderr, "JWT_SECRET (>=32 bytes) is required for the api role")
		return 2
	}
	addr := strings.TrimSpace(os.Getenv("MARKET_HTTP_ADDR"))
	if addr == "" {
		addr = "127.0.0.1:8090"
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		fmt.Fprintf(stderr, "connect database: %v\n", err)
		return 1
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		fmt.Fprintf(stderr, "ping database: %v\n", err)
		return 1
	}
	applied, err := marketpg.Migrate(ctx, pool)
	if err != nil {
		fmt.Fprintf(stderr, "migrate: %v\n", err)
		return 1
	}
	if len(applied) > 0 {
		fmt.Fprintf(stdout, "market-core applied %d migration(s)\n", len(applied))
	}
	srv, err := httpapi.NewServer(httpapi.Config{
		Pool:           pool,
		JWTSecret:      []byte(secret),
		CORSOrigins:    splitEnv("MARKET_CORS_ORIGINS", "http://127.0.0.1:3001,http://localhost:3001"),
		WSHistory:      envInt("MARKET_WS_HISTORY", 256),
		WSPollInterval: envDurationMS("MARKET_WS_POLL_INTERVAL", 200*time.Millisecond),
		Drain:          httpapi.LocalDrain(pool),
	})
	if err != nil {
		fmt.Fprintf(stderr, "init server: %v\n", err)
		return 1
	}
	defer srv.Close()
	httpServer := &http.Server{
		Addr:              addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
		srv.Close()
	}()
	fmt.Fprintf(stdout, "market-core api listening on %s\n", addr)
	if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintf(stderr, "serve: %v\n", err)
		return 1
	}
	return 0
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
		if role == "api" {
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return runAPI(ctx, stdout, stderr)
		}
		fmt.Fprintf(stdout, "market-core role %s: skeleton only (S0); process split lands in S1e\n", role)
		return 0
	}
}

func usage(w io.Writer) {
	fmt.Fprintln(w, "usage: market-core <version|help|api|engine|settler|ai|controller|reconciler|surveillance>")
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}
