package bench

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"quantsage/market/internal/domain"
	"quantsage/market/internal/marketpg"
)

// SeedFile is the fixture manifest written by `market-bench seed` into the
// private results directory (mode 0600; contains tokens and DSNs).
type SeedFile struct {
	SchemaVersion int            `json:"schema_version"`
	CreatedAt     string         `json:"created_at"`
	DatabaseName  string         `json:"database_name"`
	DatabaseURL   string         `json:"database_url"`
	AdminDSN      string         `json:"admin_dsn"`
	MarketID      string         `json:"market_id"`
	TradeDate     string         `json:"trade_date"`
	Symbols       []SeedSymbol   `json:"symbols"`
	AdminUserID   int64          `json:"admin_user_id"`
	AdminToken    string         `json:"admin_token"`
	Humans        []SeedHuman    `json:"humans"`
	AITargets     []SeedAITarget `json:"ai_targets"`
	SeedShares    int64          `json:"seed_shares,omitempty"`
}

// SeedSymbol is one synthetic benchmark symbol with its frozen price band.
type SeedSymbol struct {
	Symbol       string `json:"symbol"`
	ShardID      int    `json:"shard_id"`
	PrevClose    int64  `json:"prev_close"`
	LimitUp      int64  `json:"limit_up"`
	LimitDown    int64  `json:"limit_down"`
	IssuedShares int64  `json:"issued_shares"`
	FloatShares  int64  `json:"float_shares"`
}

// SeedHuman is one simulated human account with a pre-signed session token.
type SeedHuman struct {
	UserID    int64  `json:"user_id"`
	Email     string `json:"email"`
	AccountID string `json:"account_id"`
	Token     string `json:"token"`
}

// SeedAITarget is one (identity, style) population target in the fixture.
type SeedAITarget struct {
	Identity string `json:"identity"`
	Style    string `json:"style"`
	Count    int    `json:"count"`
}

// aiCalibrationCombos is the S2e calibration composition order (11 groups).
// Bench counts are derived proportionally from it; these are experiment
// fixtures, never product defaults.
var aiCalibrationCombos = []SeedAITarget{
	{Identity: "retail", Style: "conservative"},
	{Identity: "retail", Style: "steady"},
	{Identity: "retail", Style: "trend"},
	{Identity: "retail", Style: "speculative"},
	{Identity: "institution", Style: "steady"},
	{Identity: "institution", Style: "trend"},
	{Identity: "fund", Style: "steady"},
	{Identity: "fund", Style: "contrarian"},
	{Identity: "capital_player", Style: "aggressive"},
	{Identity: "market_maker", Style: "steady"},
	{Identity: "market_maker", Style: "conservative"},
}

// seedAITargets distributes total AIs proportionally over the 11 calibration
// combos: base = total/11, the first total%11 combos get base+1, zero skipped.
func seedAITargets(total int) []SeedAITarget {
	if total <= 0 {
		return []SeedAITarget{}
	}
	base := total / len(aiCalibrationCombos)
	rem := total % len(aiCalibrationCombos)
	out := make([]SeedAITarget, 0, len(aiCalibrationCombos))
	for i, c := range aiCalibrationCombos {
		n := base
		if i < rem {
			n++
		}
		if n == 0 {
			continue
		}
		out = append(out, SeedAITarget{Identity: c.Identity, Style: c.Style, Count: n})
	}
	return out
}

type seedOptions struct {
	adminDSN   string
	outDir     string
	symbols    int
	humans     int
	aiTotal    int
	seedShares int64
	shards     int
	tradeDate  string
	jwtSecret  string
	marketName string
}

func readSeedFile(path string) (SeedFile, error) {
	var sf SeedFile
	raw, err := os.ReadFile(path)
	if err != nil {
		return sf, err
	}
	if err := json.Unmarshal(raw, &sf); err != nil {
		return sf, fmt.Errorf("parse seed file: %w", err)
	}
	if sf.MarketID == "" {
		return sf, fmt.Errorf("seed file has empty market_id")
	}
	return sf, nil
}

// RunSeed implements `market-bench seed`.
func RunSeed(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("seed", flag.ContinueOnError)
	fs.SetOutput(stderr)
	opts := seedOptions{}
	fs.StringVar(&opts.adminDSN, "admin-dsn", os.Getenv("MARKET_BENCH_ADMIN_DSN"), "admin PostgreSQL URL allowed to create databases")
	fs.StringVar(&opts.outDir, "out-dir", "", "directory to write seed.json (required)")
	fs.IntVar(&opts.symbols, "symbols", 10, "number of synthetic symbols (1..100)")
	fs.IntVar(&opts.humans, "humans", 10, "number of simulated human accounts (1..256)")
	fs.IntVar(&opts.aiTotal, "ai-total", 0, "total AI participants (0..1000; proportional to S2e calibration mix)")
	fs.Int64Var(&opts.seedShares, "seed-shares", 0, "initial sellable shares issued to every human account per symbol (benchmark fixture; multiple of 100)")
	fs.IntVar(&opts.shards, "shards", 1, "number of shards used to assign symbols")
	fs.StringVar(&opts.tradeDate, "trade-date", "2027-01-04", "single benchmark trading day (YYYY-MM-DD)")
	fs.StringVar(&opts.jwtSecret, "jwt-secret", os.Getenv("JWT_SECRET"), "HS256 session secret (>=32 bytes)")
	fs.StringVar(&opts.marketName, "market-name", "", "market name (default derives from timestamp)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if err := validateSeedOptions(&opts); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if _, err := time.Parse("2006-01-02", opts.tradeDate); err != nil {
		fmt.Fprintf(stderr, "invalid --trade-date %q: %v\n", opts.tradeDate, err)
		return 2
	}
	if opts.marketName == "" {
		opts.marketName = "bench market " + opts.tradeDate
	}
	now := time.Now().UTC()
	adminPool, err := adminConnect(ctx, opts.adminDSN)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer adminPool.Close()
	dbName, dbURL, err := createTempDatabase(ctx, adminPool, opts.adminDSN, "qs_market_bench_")
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	keepDB := false
	defer func() {
		if !keepDB {
			_ = dropTempDatabase(context.Background(), adminPool, dbName)
		}
	}()
	sf, err := seedDatabase(ctx, dbURL, dbName, opts, now)
	if err != nil {
		fmt.Fprintf(stderr, "seed: %v\n", err)
		return 1
	}
	sf.AdminDSN = opts.adminDSN
	outPath := filepath.Join(opts.outDir, "seed.json")
	if err := os.MkdirAll(opts.outDir, 0o755); err != nil {
		fmt.Fprintf(stderr, "create out dir: %v\n", err)
		return 1
	}
	payload, err := json.MarshalIndent(sf, "", "  ")
	if err != nil {
		fmt.Fprintf(stderr, "marshal seed file: %v\n", err)
		return 1
	}
	if err := os.WriteFile(outPath, append(payload, '\n'), 0o600); err != nil {
		fmt.Fprintf(stderr, "write seed file: %v\n", err)
		return 1
	}
	keepDB = true
	fmt.Fprintf(stdout, "seeded database=%s market_id=%s trade_date=%s symbols=%d humans=%d ai=%d\n",
		sf.DatabaseName, sf.MarketID, sf.TradeDate, len(sf.Symbols), len(sf.Humans), opts.aiTotal)
	fmt.Fprintf(stdout, "seed_file=%s (mode 0600; contains tokens and DSNs)\n", outPath)
	return 0
}

// ensurePublicUsers creates the minimal public.users schema the market auth
// path reads when the benchmark database is brand new. No-op when the table
// already exists.
func ensurePublicUsers(ctx context.Context, pool *pgxpool.Pool) error {
	if _, err := pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS public.users (
			id BIGSERIAL PRIMARY KEY,
			email TEXT UNIQUE,
			password_hash TEXT NOT NULL DEFAULT '',
			created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
			token_version INT NOT NULL DEFAULT 0,
			role TEXT NOT NULL DEFAULT 'user'
		)`); err != nil {
		return fmt.Errorf("create public.users: %w", err)
	}
	return nil
}

func validateSeedOptions(opts *seedOptions) error {
	if strings.TrimSpace(opts.adminDSN) == "" {
		return fmt.Errorf("--admin-dsn (or MARKET_BENCH_ADMIN_DSN) is required")
	}
	if strings.TrimSpace(opts.outDir) == "" {
		return fmt.Errorf("--out-dir is required")
	}
	if opts.symbols < 1 || opts.symbols > 100 {
		return fmt.Errorf("--symbols must be within 1..100")
	}
	if opts.humans < 1 || opts.humans > 256 {
		return fmt.Errorf("--humans must be within 1..256")
	}
	if opts.aiTotal < 0 || opts.aiTotal > 1000 {
		return fmt.Errorf("--ai-total must be within 0..1000")
	}
	if opts.seedShares < 0 || opts.seedShares%100 != 0 {
		return fmt.Errorf("--seed-shares must be a non-negative multiple of 100")
	}
	if opts.shards < 1 {
		return fmt.Errorf("--shards must be positive")
	}
	if len(opts.jwtSecret) < 32 {
		return fmt.Errorf("--jwt-secret (or JWT_SECRET) must be at least 32 bytes")
	}
	return nil
}

func seedDatabase(ctx context.Context, dbURL, dbName string, opts seedOptions, now time.Time) (SeedFile, error) {
	pool, err := benchPool(ctx, dbURL)
	if err != nil {
		return SeedFile{}, fmt.Errorf("connect temp database: %w", err)
	}
	defer pool.Close()
	if err := ensurePublicUsers(ctx, pool); err != nil {
		return SeedFile{}, err
	}
	if _, err := marketpg.Migrate(ctx, pool); err != nil {
		return SeedFile{}, fmt.Errorf("migrate: %w", err)
	}
	svc := marketpg.NewService(pool)
	var adminID int64
	if err := pool.QueryRow(ctx, `INSERT INTO public.users (email, role) VALUES ($1, 'admin') RETURNING id`,
		"bench-admin@bench.local").Scan(&adminID); err != nil {
		return SeedFile{}, fmt.Errorf("insert admin user: %w", err)
	}
	adminToken, err := signSessionToken([]byte(opts.jwtSecret), adminID, 0, now, 24*time.Hour)
	if err != nil {
		return SeedFile{}, err
	}
	symbols := make([]SeedSymbol, 0, opts.symbols)
	reqs := make([]marketpg.SeasonSymbolRequest, 0, opts.symbols)
	for i := 0; i < opts.symbols; i++ {
		sym := fmt.Sprintf("600%03d", i+1)
		const prevClose, issued, floatShares = int64(1000), int64(10_000_000_000), int64(5_000_000_000)
		band, err := domain.LimitBandFor(sym, false, prevClose)
		if err != nil {
			return SeedFile{}, fmt.Errorf("limit band %s: %w", sym, err)
		}
		shard := i % opts.shards
		symbols = append(symbols, SeedSymbol{
			Symbol: sym, ShardID: shard, PrevClose: prevClose,
			LimitUp: band.UpCents, LimitDown: band.DownCents,
			IssuedShares: issued, FloatShares: floatShares,
		})
		reqs = append(reqs, marketpg.SeasonSymbolRequest{
			Symbol: sym, DisplayName: sym, ShardID: shard,
			PrevCloseCents: prevClose, IssuedShares: issued, FloatShares: floatShares,
		})
	}
	mkt, err := svc.CreateSeason(ctx, marketpg.CreateSeasonRequest{
		Name: opts.marketName, SeasonNo: 1, SeasonLabel: "S1",
		StartDate: opts.tradeDate, EndDate: opts.tradeDate,
		TradingDays: []string{opts.tradeDate}, Symbols: reqs,
		ActorUserID: adminID, RequestID: "bench-seed",
	})
	if err != nil {
		return SeedFile{}, fmt.Errorf("CreateSeason: %w", err)
	}
	aiTargets := seedAITargets(opts.aiTotal)
	if len(aiTargets) > 0 {
		pop := make([]marketpg.AIPopulationTarget, 0, len(aiTargets))
		for _, t := range aiTargets {
			pop = append(pop, marketpg.AIPopulationTarget{Identity: t.Identity, Style: t.Style, Count: t.Count})
		}
		if _, err := svc.PutAIPopulation(ctx, mkt.ID, 0, pop, "bench seed (fixture, not product default)", adminID, "bench-seed"); err != nil {
			return SeedFile{}, fmt.Errorf("PutAIPopulation: %w", err)
		}
	}
	if _, err := svc.OpenMarket(ctx, mkt.ID, "continuous", adminID, "bench-seed-open"); err != nil {
		return SeedFile{}, fmt.Errorf("OpenMarket: %w", err)
	}
	humans := make([]SeedHuman, 0, opts.humans)
	for i := 0; i < opts.humans; i++ {
		email := fmt.Sprintf("bench-human-%02d@bench.local", i+1)
		var uid int64
		if err := pool.QueryRow(ctx, `INSERT INTO public.users (email, role) VALUES ($1, 'user') RETURNING id`, email).Scan(&uid); err != nil {
			return SeedFile{}, fmt.Errorf("insert human user %d: %w", i+1, err)
		}
		acct, _, err := svc.JoinSeason(ctx, mkt.ID, uid, "bench-join")
		if err != nil {
			return SeedFile{}, fmt.Errorf("JoinSeason %d: %w", i+1, err)
		}
		tok, err := signSessionToken([]byte(opts.jwtSecret), uid, 0, now, 24*time.Hour)
		if err != nil {
			return SeedFile{}, err
		}
		if opts.seedShares > 0 {
			for _, sym := range symbols {
				if _, err := svc.IssueInitialShares(ctx, marketpg.IssueInitialSharesRequest{
					MarketID: mkt.ID, AccountID: acct.AccountID, Symbol: sym.Symbol,
					Qty: opts.seedShares, BuyDate: opts.tradeDate, SellableDate: opts.tradeDate,
				}); err != nil {
					return SeedFile{}, fmt.Errorf("IssueInitialShares human %d %s: %w", i+1, sym.Symbol, err)
				}
			}
		}
		humans = append(humans, SeedHuman{UserID: uid, Email: email, AccountID: acct.AccountID, Token: tok})
	}
	return SeedFile{
		SchemaVersion: schemaVersion,
		CreatedAt:     formatTime(now),
		DatabaseName:  dbName,
		DatabaseURL:   dbURL,
		MarketID:      mkt.ID,
		TradeDate:     opts.tradeDate,
		Symbols:       symbols,
		AdminUserID:   adminID,
		AdminToken:    adminToken,
		Humans:        humans,
		AITargets:     aiTargets,
		SeedShares:    opts.seedShares,
	}, nil
}

// RunCleanup implements `market-bench cleanup`: drops the temporary database
// created by seed / replay. Idempotent; only touches qs_market_bench_ /
// qs_market_replay_ prefixed databases.
func RunCleanup(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("cleanup", flag.ContinueOnError)
	fs.SetOutput(stderr)
	seedPath := fs.String("seed-file", "", "seed.json path (required)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*seedPath) == "" {
		fmt.Fprintln(stderr, "--seed-file is required")
		return 2
	}
	sf, err := readSeedFile(*seedPath)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if sf.AdminDSN == "" || sf.DatabaseName == "" {
		fmt.Fprintln(stderr, "seed file lacks admin_dsn/database_name")
		return 1
	}
	adminPool, err := adminConnect(ctx, sf.AdminDSN)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer adminPool.Close()
	if err := dropTempDatabase(ctx, adminPool, sf.DatabaseName); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintf(stdout, "dropped database=%s\n", sf.DatabaseName)
	return 0
}
