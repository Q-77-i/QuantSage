package bench

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/jackc/pgx/v5"

	"quantsage/market/internal/domain"
	"quantsage/market/internal/engine"
	"quantsage/market/internal/marketpg"
)

type replayOptions struct {
	mode         string
	commands     int
	snapshotTail int
	adminDSN     string
	out          string
	runID        string
}

// ReplayResult is the JSON output of `market-bench replay`.
type ReplayResult struct {
	RunMeta
	Mode           string   `json:"mode"`
	Commands       int      `json:"commands"`
	SnapshotSeq    int64    `json:"snapshot_seq"`
	SnapshotBytes  int      `json:"snapshot_bytes"`
	TailEntries    int      `json:"tail_entries"`
	RestoreMS      *float64 `json:"restore_ms"`
	ReplayMS       *float64 `json:"replay_ms"`
	USPerEntry     *float64 `json:"us_per_entry"`
	LoadEngineMS   *float64 `json:"load_engine_ms"`
	StateHashMatch bool     `json:"state_hash_match"`
	Note           string   `json:"note,omitempty"`
}

func parseReplayOptions(args []string, stderr io.Writer) (replayOptions, int) {
	fs := flag.NewFlagSet("replay", flag.ContinueOnError)
	fs.SetOutput(stderr)
	opts := replayOptions{}
	fs.StringVar(&opts.mode, "mode", "memory", "memory or pg")
	fs.IntVar(&opts.commands, "commands", 10000, "total journal commands to generate")
	fs.IntVar(&opts.snapshotTail, "snapshot-tail", 1000, "journal entries after the snapshot")
	fs.StringVar(&opts.adminDSN, "admin-dsn", os.Getenv("MARKET_BENCH_ADMIN_DSN"), "admin PostgreSQL URL (required for --mode pg)")
	fs.StringVar(&opts.out, "out", "", "result JSON output path (required)")
	fs.StringVar(&opts.runID, "run-id", "", "run id (default derived)")
	if err := fs.Parse(args); err != nil {
		return opts, 2
	}
	if opts.mode != "memory" && opts.mode != "pg" {
		fmt.Fprintln(stderr, "--mode must be memory or pg")
		return opts, 2
	}
	if opts.commands < 1 {
		fmt.Fprintln(stderr, "--commands must be >= 1")
		return opts, 2
	}
	if opts.snapshotTail < 1 || opts.snapshotTail > opts.commands {
		fmt.Fprintln(stderr, "--snapshot-tail must be within 1..commands")
		return opts, 2
	}
	if opts.mode == "pg" && opts.adminDSN == "" {
		fmt.Fprintln(stderr, "--admin-dsn (or MARKET_BENCH_ADMIN_DSN) is required for --mode pg")
		return opts, 2
	}
	if opts.out == "" {
		fmt.Fprintln(stderr, "--out is required")
		return opts, 2
	}
	return opts, 0
}

const replayDepth = 5

// replayCommand produces a deterministic stream of commands: the first
// 2*depth place a resting book from a maker account, the rest alternate
// marketable IOC buys/sells from two taker accounts.
func replayCommand(seq int, syms []engine.SymbolConfig) engine.Command {
	symbol := syms[0].Symbol
	if seq <= 2*replayDepth {
		lvl := (seq + 1) / 2
		side := domain.SideBuy
		price := int64(1000 - lvl)
		if seq%2 == 0 {
			side = domain.SideSell
			price = int64(1000 + lvl - 1)
		}
		return benchSubmit(fmt.Sprintf("rseed-%d", seq), fmt.Sprintf("rseed-c-%d", seq), "bench-maker", symbol,
			side, domain.OrderTypeLimit, domain.TIFDay, price, 1_000_000_000)
	}
	side := domain.SideBuy
	acct := "bench-buyer"
	if (seq-2*replayDepth)%2 == 1 {
		side = domain.SideSell
		acct = "bench-seller"
	}
	return benchSubmit(fmt.Sprintf("rmkt-%d", seq), fmt.Sprintf("rmkt-c-%d", seq), acct, symbol,
		side, domain.OrderTypeMarket, domain.TIFIOC, 0, 100)
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// RunReplay implements `market-bench replay`.
func RunReplay(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	opts, code := parseReplayOptions(args, stderr)
	if code != 0 {
		return code
	}
	runID := opts.runID
	if runID == "" {
		runID = newRunID("replay")
	}
	started := time.Now().UTC()
	syms := benchSymbolConfigs(1)
	snapshotSeq := int64(opts.commands - opts.snapshotTail)
	cfg := engine.Config{TradeDate: domain.Date(benchTradeDate), InitialPhase: engine.PhaseContinuous, Symbols: syms}
	e, err := engine.NewEngine(cfg)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	for seq := 1; seq <= int(snapshotSeq); seq++ {
		if _, err := e.ProcessCommand(replayCommand(seq, syms)); err != nil {
			fmt.Fprintf(stderr, "generate seq %d: %v\n", seq, err)
			return 1
		}
	}
	snap, err := e.Snapshot()
	if err != nil {
		fmt.Fprintf(stderr, "snapshot: %v\n", err)
		return 1
	}
	snapHash := sha256Hex(snap)
	e = nil
	tmp, err := engine.RestoreSnapshot(snap)
	if err != nil {
		fmt.Fprintf(stderr, "restore snapshot: %v\n", err)
		return 1
	}
	tail := make([]engine.JournalEntry, 0, opts.snapshotTail)
	for seq := int(snapshotSeq) + 1; seq <= opts.commands; seq++ {
		cmd := replayCommand(seq, syms)
		res, err := tmp.ProcessCommand(cmd)
		if err != nil {
			fmt.Fprintf(stderr, "generate tail seq %d: %v\n", seq, err)
			return 1
		}
		tail = append(tail, engine.JournalEntry{Seq: res.Seq, Command: cmd, Result: res})
	}
	expectedHash, err := tmp.StateHash()
	if err != nil {
		fmt.Fprintf(stderr, "expected state hash: %v\n", err)
		return 1
	}

	result := ReplayResult{
		Mode: opts.mode, Commands: opts.commands, SnapshotSeq: snapshotSeq,
		SnapshotBytes: len(snap), TailEntries: len(tail),
	}
	switch opts.mode {
	case "memory":
		t0 := time.Now()
		restored, err := engine.RestoreSnapshot(snap)
		restoreDur := time.Since(t0)
		if err != nil {
			fmt.Fprintf(stderr, "restore snapshot: %v\n", err)
			return 1
		}
		t1 := time.Now()
		if err := engine.ReplayEntries(restored, tail); err != nil {
			fmt.Fprintf(stderr, "replay entries: %v\n", err)
			return 1
		}
		replayDur := time.Since(t1)
		gotHash, err := restored.StateHash()
		if err != nil {
			fmt.Fprintf(stderr, "state hash: %v\n", err)
			return 1
		}
		result.StateHashMatch = gotHash == expectedHash && restored.LastSeq() == int64(opts.commands)
		restoreMS := float64(restoreDur) / float64(time.Millisecond)
		replayMS := float64(replayDur) / float64(time.Millisecond)
		usPerEntry := float64(replayDur.Nanoseconds()) / 1000.0 / float64(len(tail))
		result.RestoreMS = &restoreMS
		result.ReplayMS = &replayMS
		result.USPerEntry = roundPtr(&usPerEntry, 3)
		result.Note = "memory mode: in-process RestoreSnapshot + ReplayEntries; load_engine_ms null"
	case "pg":
		loadMS, match, err := runReplayPG(ctx, opts.adminDSN, snap, snapHash, tail, expectedHash, int64(opts.commands))
		if err != nil {
			fmt.Fprintf(stderr, "pg replay: %v\n", err)
			return 1
		}
		ms := roundTo(loadMS, 3)
		result.LoadEngineMS = &ms
		result.StateHashMatch = match
		result.Note = "pg mode: timed EngineHost.AcquireLease + LoadEngine against a temporary database; restore/replay breakdown null"
	}
	ended := time.Now().UTC()
	meta := newRunMeta("replay", runID, "", "", 0)
	meta.StartedAt = formatTime(started)
	meta.EndedAt = formatTime(ended)
	meta.DurationSeconds = roundTo(ended.Sub(started).Seconds(), 3)
	meta.Config = map[string]any{"mode": opts.mode, "commands": opts.commands, "snapshot_tail": opts.snapshotTail}
	result.RunMeta = meta
	if err := writeJSONFile(opts.out, result); err != nil {
		fmt.Fprintf(stderr, "write result: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "replay mode=%s commands=%d snapshot_seq=%d tail=%d state_hash_match=%v out=%s\n",
		opts.mode, opts.commands, snapshotSeq, len(tail), result.StateHashMatch, opts.out)
	return 0
}

func runReplayPG(ctx context.Context, adminDSN string, snap []byte, snapHash string, tail []engine.JournalEntry, expectedHash string, totalCommands int64) (float64, bool, error) {
	adminPool, err := adminConnect(ctx, adminDSN)
	if err != nil {
		return 0, false, err
	}
	defer adminPool.Close()
	dbName, dbURL, err := createTempDatabase(ctx, adminPool, adminDSN, "qs_market_replay_")
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = dropTempDatabase(context.Background(), adminPool, dbName) }()
	pool, err := benchPool(ctx, dbURL)
	if err != nil {
		return 0, false, fmt.Errorf("connect temp database: %w", err)
	}
	defer pool.Close()
	if err := ensurePublicUsers(ctx, pool); err != nil {
		return 0, false, err
	}
	if _, err := marketpg.Migrate(ctx, pool); err != nil {
		return 0, false, fmt.Errorf("migrate: %w", err)
	}
	svc := marketpg.NewService(pool)
	marketID, err := svc.CreateMarket(ctx, marketpg.CreateMarketRequest{
		Name: "bench replay", SeasonNo: 1, Phase: engine.PhaseContinuous,
		StartDate: benchTradeDate, EndDate: benchTradeDate, TradeDate: benchTradeDate,
	})
	if err != nil {
		return 0, false, fmt.Errorf("CreateMarket: %w", err)
	}
	mid, err := uuidParam(marketID)
	if err != nil {
		return 0, false, err
	}
	snapSeq := totalCommands - int64(len(tail))
	if _, err := pool.Exec(ctx, `
		INSERT INTO market.engine_snapshots (shard_id, seq, market_id, epoch, state, state_hash)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		0, snapSeq, mid, int64(1), snap, snapHash); err != nil {
		return 0, false, fmt.Errorf("insert snapshot: %w", err)
	}
	rows := make([][]any, 0, len(tail))
	for _, entry := range tail {
		payload, err := json.Marshal(entry)
		if err != nil {
			return 0, false, err
		}
		rows = append(rows, []any{0, entry.Seq, mid, int64(1), string(entry.Command.Type), payload})
	}
	if _, err := pool.CopyFrom(ctx, pgx.Identifier{"market", "engine_journal"},
		[]string{"shard_id", "seq", "market_id", "epoch", "event_type", "payload"}, pgx.CopyFromRows(rows)); err != nil {
		return 0, false, fmt.Errorf("copy journal: %w", err)
	}
	host, err := marketpg.NewEngineHost(pool, marketpg.EngineHostConfig{
		MarketID: marketID, ShardID: 0, LeaderID: "bench-replay", LeaseTTL: 30 * time.Second, SnapshotEvery: 0,
	})
	if err != nil {
		return 0, false, err
	}
	if _, err := host.AcquireLease(ctx); err != nil {
		return 0, false, fmt.Errorf("acquire lease: %w", err)
	}
	defer func() {
		rctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = host.ReleaseLease(rctx)
	}()
	t0 := time.Now()
	if err := host.LoadEngine(ctx); err != nil {
		return 0, false, fmt.Errorf("LoadEngine: %w", err)
	}
	loadMS := float64(time.Since(t0)) / float64(time.Millisecond)
	gotHash, err := host.CurrentStateHash()
	if err != nil {
		return 0, false, err
	}
	match := gotHash == expectedHash && host.LastSeq() == totalCommands
	return loadMS, match, nil
}
