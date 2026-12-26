package roleproc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"quantsage/market/internal/httpapi"
	"quantsage/market/internal/marketpg"
)

func runAPI(ctx context.Context, stdout, stderr io.Writer) int {
	dsn, ok := requiredEnv(stderr, "MARKET_DATABASE_URL")
	if !ok {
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
	pool, ok := openPool(ctx, dsn, stdout, stderr)
	if !ok {
		return 1
	}
	defer pool.Close()
	// Local single-process mode keeps S1d's convenience; multi-process drills
	// set MARKET_LOCAL_WORKER=0 so engine / settler / controller are separate
	// processes and the API waits for the controller to finalize daily close.
	localWorker := true
	switch strings.ToLower(strings.TrimSpace(os.Getenv("MARKET_LOCAL_WORKER"))) {
	case "0", "false", "off", "no":
		localWorker = false
	}
	var drain marketpg.DrainFunc
	var closeWait time.Duration
	if localWorker {
		drain = httpapi.LocalDrain(pool)
	} else {
		closeWait = envDurationMS("MARKET_CLOSE_WAIT_MS", 10*time.Second)
	}
	instanceID := strings.TrimSpace(os.Getenv("MARKET_API_INSTANCE_ID"))
	if instanceID == "" {
		host, _ := os.Hostname()
		if host == "" {
			host = "api"
		}
		instanceID = host + "-" + marketpg.NewUUID()[:8]
	}
	srv, err := httpapi.NewServer(httpapi.Config{
		Pool:             pool,
		JWTSecret:        []byte(secret),
		CORSOrigins:      splitEnv("MARKET_CORS_ORIGINS", "http://127.0.0.1:3001,http://localhost:3001"),
		WSHistory:        envInt("MARKET_WS_HISTORY", 256),
		WSPollInterval:   envDurationMS("MARKET_WS_POLL_INTERVAL_MS", 200*time.Millisecond),
		Drain:            drain,
		CloseWait:        closeWait,
		Logger:           newLogger(stderr),
		NATSURL:          strings.TrimSpace(os.Getenv("MARKET_NATS_URL")),
		InstanceID:       instanceID,
		WSControlTimeout: envDurationMS("MARKET_WS_CONTROL_TIMEOUT_MS", 2*time.Second),
		WSInterestTTL:    envDurationMS("MARKET_WS_INTEREST_TTL_MS", 15*time.Second),
	})
	if err != nil {
		fmt.Fprintf(stderr, "init server: %v\n", err)
		return 1
	}
	defer srv.Close()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		fmt.Fprintf(stderr, "listen %s: %v\n", addr, err)
		return 1
	}
	httpServer := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	done := make(chan struct{})
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
		srv.Close()
		close(done)
	}()
	fmt.Fprintf(stdout, "READY api http://%s\n", ln.Addr().String())
	if err := httpServer.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintf(stderr, "serve: %v\n", err)
		return 1
	}
	<-done
	return 0
}
