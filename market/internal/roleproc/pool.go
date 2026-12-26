package roleproc

import (
	"context"
	"os"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

// poolEnvInt parses a positive integer pool setting. Unset, invalid, or
// non-positive values return 0, which keeps the pgx default.
func poolEnvInt(name string) int {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return 0
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

// applyPoolEnv applies the optional MARKET_DB_MAX_CONNS / MARKET_DB_MIN_CONNS
// overrides. Unset values keep the parsed defaults; if min > max, min is
// clamped to max.
func applyPoolEnv(cfg *pgxpool.Config) {
	if maxConns := poolEnvInt("MARKET_DB_MAX_CONNS"); maxConns > 0 {
		cfg.MaxConns = int32(maxConns)
	}
	if minConns := poolEnvInt("MARKET_DB_MIN_CONNS"); minConns > 0 {
		cfg.MinConns = int32(minConns)
	}
	if cfg.MinConns > cfg.MaxConns {
		cfg.MinConns = cfg.MaxConns
	}
}

func newPool(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	applyPoolEnv(cfg)
	return pgxpool.NewWithConfig(ctx, cfg)
}
