// Package bench implements the P6-Sm S3a benchmark tooling: deterministic
// fixtures, load generators, micro/replay benchmarks, resource sampling and
// SLO summarisation. It is a benchmark tool only; nothing in production code
// imports it.
package bench

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

const schemaVersion = 1

const toolName = "market-bench"

// HostInfo records the environment a benchmark result was produced on.
type HostInfo struct {
	Hostname string `json:"hostname,omitempty"`
	GOOS     string `json:"goos"`
	GOARCH   string `json:"goarch"`
	NumCPU   int    `json:"num_cpu"`
	Go       string `json:"go"`
}

// RunMeta is the common result metadata embedded in every market-bench JSON
// output (SPEC §7.5).
type RunMeta struct {
	SchemaVersion   int            `json:"schema_version"`
	Tool            string         `json:"tool"`
	Subcommand      string         `json:"subcommand"`
	RunID           string         `json:"run_id"`
	Scenario        string         `json:"scenario,omitempty"`
	Tier            string         `json:"tier,omitempty"`
	TierIndex       int            `json:"tier_index,omitempty"`
	GitCommit       string         `json:"git_commit"`
	StartedAt       string         `json:"started_at"`
	EndedAt         string         `json:"ended_at"`
	DurationSeconds float64        `json:"duration_seconds"`
	Config          map[string]any `json:"config,omitempty"`
	Host            HostInfo       `json:"host"`
}

func newRunMeta(subcommand, runID, scenario, tier string, tierIndex int) RunMeta {
	return RunMeta{
		SchemaVersion: schemaVersion,
		Tool:          toolName,
		Subcommand:    subcommand,
		RunID:         runID,
		Scenario:      scenario,
		Tier:          tier,
		TierIndex:     tierIndex,
		GitCommit:     os.Getenv("MARKET_BENCH_GIT_COMMIT"),
		Host:          currentHost(),
	}
}

func currentHost() HostInfo {
	h, _ := os.Hostname()
	return HostInfo{Hostname: h, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, NumCPU: runtime.NumCPU(), Go: runtime.Version()}
}

func formatTime(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

func parseTimeAny(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{
		"2006-01-02T15:04:05.000Z",
		time.RFC3339Nano,
		time.RFC3339,
	} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

func newRunID(prefix string) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%s-%s-%s", prefix, time.Now().UTC().Format("20060102T150405"), hex.EncodeToString(b[:]))
}

func safeFileName(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return newRunID("run")
	}
	var b strings.Builder
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	return b.String()
}

func writeJSONFile(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	return os.WriteFile(path, b, 0o644)
}

func roundTo(v float64, digits int) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	p := math.Pow10(digits)
	return math.Round(v*p) / p
}

func roundPtr(v *float64, digits int) *float64 {
	if v == nil {
		return nil
	}
	r := roundTo(*v, digits)
	return &r
}

// LatencyStats is a client-observed latency summary in milliseconds (or
// nanoseconds for micro benchmarks, where the field names carry the unit).
type LatencyStats struct {
	P50   float64 `json:"p50"`
	P95   float64 `json:"p95"`
	P99   float64 `json:"p99"`
	Max   float64 `json:"max"`
	Min   float64 `json:"min"`
	Count int64   `json:"count"`
}

// percentile returns the nearest-rank percentile (0..1). Callers pass a copy
// or own the slice; samples must be non-empty.
func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	if p <= 0 {
		return sorted[0]
	}
	if p >= 1 {
		return sorted[len(sorted)-1]
	}
	idx := int(math.Round(float64(len(sorted)-1) * p))
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

// summarizeSamples sorts a copy of samples and returns nearest-rank p50/p95/p99.
func summarizeSamples(samples []float64) *LatencyStats {
	if len(samples) == 0 {
		return nil
	}
	cp := append([]float64(nil), samples...)
	sort.Float64s(cp)
	return &LatencyStats{
		P50:   roundTo(percentile(cp, 0.50), 3),
		P95:   roundTo(percentile(cp, 0.95), 3),
		P99:   roundTo(percentile(cp, 0.99), 3),
		Max:   roundTo(cp[len(cp)-1], 3),
		Min:   roundTo(cp[0], 3),
		Count: int64(len(cp)),
	}
}

func poolEnvInt(name string) int {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return 0
	}
	var n int
	if _, err := fmt.Sscanf(raw, "%d", &n); err != nil || n <= 0 {
		return 0
	}
	return n
}

// benchPool opens a pgxpool with the same optional MARKET_DB_MAX_CONNS /
// MARKET_DB_MIN_CONNS overrides as market-core roles.
func benchPool(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	if maxConns := poolEnvInt("MARKET_DB_MAX_CONNS"); maxConns > 0 {
		cfg.MaxConns = int32(maxConns)
	}
	if minConns := poolEnvInt("MARKET_DB_MIN_CONNS"); minConns > 0 {
		cfg.MinConns = int32(minConns)
	}
	if cfg.MinConns > cfg.MaxConns {
		cfg.MinConns = cfg.MaxConns
	}
	return pgxpool.NewWithConfig(ctx, cfg)
}

// uuidParam parses a canonical UUID string into pgtype.UUID for SQL params
// and COPY rows.
func uuidParam(raw string) (pgtype.UUID, error) {
	clean := strings.ReplaceAll(strings.TrimSpace(raw), "-", "")
	b, err := hex.DecodeString(clean)
	if err != nil || len(b) != 16 {
		return pgtype.UUID{}, fmt.Errorf("invalid uuid %q", raw)
	}
	var u pgtype.UUID
	copy(u.Bytes[:], b)
	u.Valid = true
	return u, nil
}

func closePoolQuiet(pool *pgxpool.Pool) {
	if pool != nil {
		pool.Close()
	}
}
