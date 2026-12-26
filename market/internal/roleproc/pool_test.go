package roleproc

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestApplyPoolEnv(t *testing.T) {
	cfg, err := pgxpool.ParseConfig("postgres://user:pass@127.0.0.1:5432/db?sslmode=disable")
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	defaultMax := cfg.MaxConns
	t.Setenv("MARKET_DB_MAX_CONNS", "")
	t.Setenv("MARKET_DB_MIN_CONNS", "")
	applyPoolEnv(cfg)
	if cfg.MaxConns != defaultMax {
		t.Fatalf("unset env changed MaxConns: %d -> %d", defaultMax, cfg.MaxConns)
	}

	t.Setenv("MARKET_DB_MAX_CONNS", "32")
	t.Setenv("MARKET_DB_MIN_CONNS", "4")
	cfg, _ = pgxpool.ParseConfig("postgres://user:pass@127.0.0.1:5432/db?sslmode=disable")
	applyPoolEnv(cfg)
	if cfg.MaxConns != 32 || cfg.MinConns != 4 {
		t.Fatalf("env applied = min %d max %d, want 4/32", cfg.MinConns, cfg.MaxConns)
	}

	// Invalid / non-positive values are ignored.
	t.Setenv("MARKET_DB_MAX_CONNS", "abc")
	t.Setenv("MARKET_DB_MIN_CONNS", "0")
	cfg, _ = pgxpool.ParseConfig("postgres://user:pass@127.0.0.1:5432/db?sslmode=disable")
	applyPoolEnv(cfg)
	if cfg.MaxConns != defaultMax {
		t.Fatalf("invalid env changed MaxConns: %d", cfg.MaxConns)
	}

	// min > max is clamped to max.
	t.Setenv("MARKET_DB_MAX_CONNS", "8")
	t.Setenv("MARKET_DB_MIN_CONNS", "16")
	cfg, _ = pgxpool.ParseConfig("postgres://user:pass@127.0.0.1:5432/db?sslmode=disable")
	applyPoolEnv(cfg)
	if cfg.MaxConns != 8 || cfg.MinConns != 8 {
		t.Fatalf("min>max = min %d max %d, want 8/8", cfg.MinConns, cfg.MaxConns)
	}
}
