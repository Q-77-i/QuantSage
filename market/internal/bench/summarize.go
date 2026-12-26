package bench

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"quantsage/market/internal/marketpg"
)

// SLOThresholds are the default thresholds from SPEC §7.3 (initial values,
// revised by S3 measurements). The engine processing target band is
// 300–500ms; pass/fail uses the upper bound 500ms.
type SLOThresholds struct {
	IntakeP99MS           float64 `json:"intake_p99_ms"`
	EngineProcessingP99MS float64 `json:"engine_processing_p99_ms"`
	WSFanoutP99MS         float64 `json:"ws_fanout_p99_ms"`
	CancelEffectiveP99MS  float64 `json:"cancel_effective_p99_ms"`
	SettleLagP95MS        float64 `json:"settle_lag_p95_ms"`
	SettleLagP99MS        float64 `json:"settle_lag_p99_ms"`
	ErrorRate             float64 `json:"error_rate"`
}

func defaultSLOThresholds() SLOThresholds {
	return SLOThresholds{
		IntakeP99MS: 200, EngineProcessingP99MS: 500, WSFanoutP99MS: 500,
		CancelEffectiveP99MS: 500, SettleLagP95MS: 2000, SettleLagP99MS: 5000, ErrorRate: 0.001,
	}
}

type sloFile struct {
	IntakeP99MS           *float64 `json:"intake_p99_ms"`
	EngineProcessingP99MS *float64 `json:"engine_processing_p99_ms"`
	WSFanoutP99MS         *float64 `json:"ws_fanout_p99_ms"`
	CancelEffectiveP99MS  *float64 `json:"cancel_effective_p99_ms"`
	SettleLagP95MS        *float64 `json:"settle_lag_p95_ms"`
	SettleLagP99MS        *float64 `json:"settle_lag_p99_ms"`
	ErrorRate             *float64 `json:"error_rate"`
}

func loadSLOThresholds(path string) (SLOThresholds, error) {
	t := defaultSLOThresholds()
	if strings.TrimSpace(path) == "" {
		return t, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return t, err
	}
	var f sloFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return t, fmt.Errorf("parse slo file: %w", err)
	}
	if f.IntakeP99MS != nil {
		t.IntakeP99MS = *f.IntakeP99MS
	}
	if f.EngineProcessingP99MS != nil {
		t.EngineProcessingP99MS = *f.EngineProcessingP99MS
	}
	if f.WSFanoutP99MS != nil {
		t.WSFanoutP99MS = *f.WSFanoutP99MS
	}
	if f.CancelEffectiveP99MS != nil {
		t.CancelEffectiveP99MS = *f.CancelEffectiveP99MS
	}
	if f.SettleLagP95MS != nil {
		t.SettleLagP95MS = *f.SettleLagP95MS
	}
	if f.SettleLagP99MS != nil {
		t.SettleLagP99MS = *f.SettleLagP99MS
	}
	if f.ErrorRate != nil {
		t.ErrorRate = *f.ErrorRate
	}
	return t, nil
}

// SLOStatus is one metric's evaluation.
type SLOStatus struct {
	Value     *float64 `json:"value"`
	Threshold float64  `json:"threshold"`
	Status    string   `json:"status"`
	Note      string   `json:"note,omitempty"`
}

// HTTPClientSummary is the client side of a load-http run.
type HTTPClientSummary struct {
	Requests        HTTPRequests     `json:"requests"`
	LatencyMS       HTTPLatency      `json:"latency_ms"`
	ActionCounts    map[string]int64 `json:"action_counts"`
	BusinessRejects map[string]int64 `json:"business_rejects"`
}

// WSClientSummary is the client side of a load-ws run.
type WSClientSummary struct {
	Conns         WSConns                  `json:"conns"`
	Channels      []string                 `json:"channels"`
	Messages      WSMessages               `json:"messages"`
	FanoutMS      *LatencyStats            `json:"fanout_ms"`
	ByChannelKind map[string]*LatencyStats `json:"by_channel_kind"`
}

// DBPercentiles is a DB-derived latency distribution in milliseconds.
type DBPercentiles struct {
	P50   *float64 `json:"p50"`
	P95   *float64 `json:"p95"`
	P99   *float64 `json:"p99"`
	Count int64    `json:"count"`
	Note  string   `json:"note,omitempty"`
}

// SettleLagStats is the trade settlement lag distribution.
type SettleLagStats struct {
	P50       *float64 `json:"p50"`
	P95       *float64 `json:"p95"`
	P99       *float64 `json:"p99"`
	Count     int64    `json:"count"`
	Unsettled int64    `json:"unsettled"`
}

// DBCounts are window-scoped counts derived from PostgreSQL.
type DBCounts struct {
	EngineSubmitCommands int64 `json:"engine_submit_commands"`
	EngineCancelCommands int64 `json:"engine_cancel_commands"`
	OrdersSubmitted      int64 `json:"orders_submitted"`
	OrdersRejected       int64 `json:"orders_rejected"`
	OrdersCancelled      int64 `json:"orders_cancelled"`
	Trades               int64 `json:"trades"`
	TradesSettled        int64 `json:"trades_settled"`
	OrderFills           int64 `json:"order_fills"`
	JournalEntries       int64 `json:"journal_entries"`
	JournalBytes         int64 `json:"journal_bytes"`
}

// DBStats groups all DB-derived metrics for one tier window.
type DBStats struct {
	EngineProcessingMS *DBPercentiles  `json:"engine_processing_ms"`
	CancelEffectiveMS  *DBPercentiles  `json:"cancel_effective_ms"`
	SettleLagMS        *SettleLagStats `json:"settle_lag_ms"`
	Counts             DBCounts        `json:"counts"`
	JournalBytesPerSec *float64        `json:"journal_bytes_per_sec"`
}

// ObservedRates are window counts divided by the tier duration.
type ObservedRates struct {
	SubmitsPerSec       *float64 `json:"submits_per_sec"`
	CancelsPerSec       *float64 `json:"cancels_per_sec"`
	TradesPerSec        *float64 `json:"trades_per_sec"`
	SettledTradesPerSec *float64 `json:"settled_trades_per_sec"`
	JournalBytesPerSec  *float64 `json:"journal_bytes_per_sec"`
}

// TierSummary is the evaluated result of one (scenario, tier) pair.
type TierSummary struct {
	Scenario        string               `json:"scenario"`
	Tier            string               `json:"tier"`
	TierIndex       int                  `json:"tier_index"`
	RunID           string               `json:"run_id"`
	HTTPRunID       string               `json:"http_run_id,omitempty"`
	WSRunID         string               `json:"ws_run_id,omitempty"`
	StartedAt       string               `json:"started_at"`
	EndedAt         string               `json:"ended_at"`
	DurationSeconds float64              `json:"duration_seconds"`
	SLO             map[string]SLOStatus `json:"slo"`
	DB              *DBStats             `json:"db,omitempty"`
	HTTP            *HTTPClientSummary   `json:"http,omitempty"`
	WS              *WSClientSummary     `json:"ws,omitempty"`
	ObservedRates   *ObservedRates       `json:"observed_rates,omitempty"`
	Overall         string               `json:"overall"`
	Notes           []string             `json:"notes,omitempty"`
}

// ScenarioSummary aggregates tiers for one scenario and marks saturation.
type ScenarioSummary struct {
	Tiers            []string `json:"tiers"`
	SaturationTier   string   `json:"saturation_tier,omitempty"`
	SaturationStatus string   `json:"saturation_status"`
	SafeRatio        float64  `json:"safe_ratio"`
	SafeTier         string   `json:"safe_tier,omitempty"`
	Notes            []string `json:"notes,omitempty"`
}

// ReconcileSummary records the reconciliation result associated with the run.
type ReconcileSummary struct {
	RunID  string `json:"run_id,omitempty"`
	Status string `json:"status"`
	Passed bool   `json:"passed"`
	Breaks int    `json:"breaks"`
	Error  string `json:"error,omitempty"`
}

// CapacityInputs are the explicit inputs to the §7.1 N_ai_max formula.
type CapacityInputs struct {
	Alpha               *float64 `json:"alpha,omitempty"`
	COrderOrdersPerSec  *float64 `json:"c_order_orders_per_sec,omitempty"`
	CSettleTradesPerSec *float64 `json:"c_settle_trades_per_sec,omitempty"`
	HumanPeakOrderRate  *float64 `json:"human_peak_order_rate,omitempty"`
	HumanFillRatePerSec *float64 `json:"human_fill_rate_per_sec,omitempty"`
	AIDecisionHz        *float64 `json:"ai_decision_hz,omitempty"`
	POrderPlusPCancel   *float64 `json:"p_order_plus_p_cancel,omitempty"`
	AIFillRatePerAI     *float64 `json:"ai_fill_rate_per_ai,omitempty"`
}

// CapacitySummary is the evaluated N_ai_max formula (order + settlement
// constraints; WS / memory / WAL / recovery constraints are added by the
// S3d report).
type CapacitySummary struct {
	Alpha        float64        `json:"alpha"`
	Inputs       CapacityInputs `json:"inputs"`
	NAIMaxOrder  *float64       `json:"n_ai_max_order"`
	NAIMaxSettle *float64       `json:"n_ai_max_settle"`
	NAIMax       *float64       `json:"n_ai_max"`
	Notes        []string       `json:"notes,omitempty"`
}

func computeCapacity(inputs *CapacityInputs) *CapacitySummary {
	cs := &CapacitySummary{Alpha: 0.6}
	if inputs == nil {
		cs.Notes = append(cs.Notes, "--capacity-inputs not provided; capacity formula not computed")
		return cs
	}
	cs.Inputs = *inputs
	if inputs.Alpha != nil && *inputs.Alpha > 0 {
		cs.Alpha = *inputs.Alpha
	}
	if inputs.COrderOrdersPerSec != nil && inputs.HumanPeakOrderRate != nil &&
		inputs.AIDecisionHz != nil && inputs.POrderPlusPCancel != nil {
		denom := *inputs.AIDecisionHz * *inputs.POrderPlusPCancel
		if denom <= 0 {
			cs.Notes = append(cs.Notes, "order constraint skipped: ai_decision_hz * p_order_plus_p_cancel must be > 0")
		} else {
			v := (cs.Alpha**inputs.COrderOrdersPerSec - *inputs.HumanPeakOrderRate) / denom
			if v < 0 {
				v = 0
				cs.Notes = append(cs.Notes, "order constraint clamped to 0 (alpha * C_order < human_peak_order_rate)")
			}
			v = roundTo(v, 2)
			cs.NAIMaxOrder = &v
		}
	} else {
		cs.Notes = append(cs.Notes, "order constraint skipped: missing c_order_orders_per_sec / human_peak_order_rate / ai_decision_hz / p_order_plus_p_cancel")
	}
	if inputs.CSettleTradesPerSec != nil && inputs.HumanFillRatePerSec != nil && inputs.AIFillRatePerAI != nil {
		if *inputs.AIFillRatePerAI <= 0 {
			cs.Notes = append(cs.Notes, "settle constraint skipped: ai_fill_rate_per_ai must be > 0")
		} else {
			v := (cs.Alpha**inputs.CSettleTradesPerSec - *inputs.HumanFillRatePerSec) / *inputs.AIFillRatePerAI
			if v < 0 {
				v = 0
				cs.Notes = append(cs.Notes, "settle constraint clamped to 0 (alpha * C_settle < human_fill_rate_per_sec)")
			}
			v = roundTo(v, 2)
			cs.NAIMaxSettle = &v
		}
	} else {
		cs.Notes = append(cs.Notes, "settle constraint skipped: missing c_settle_trades_per_sec / human_fill_rate_per_sec / ai_fill_rate_per_ai")
	}
	switch {
	case cs.NAIMaxOrder != nil && cs.NAIMaxSettle != nil:
		v := *cs.NAIMaxOrder
		if *cs.NAIMaxSettle < v {
			v = *cs.NAIMaxSettle
		}
		cs.NAIMax = &v
	case cs.NAIMaxOrder != nil:
		v := *cs.NAIMaxOrder
		cs.NAIMax = &v
	case cs.NAIMaxSettle != nil:
		v := *cs.NAIMaxSettle
		cs.NAIMax = &v
	}
	return cs
}

// Summary is the JSON output of `market-bench summarize`.
type Summary struct {
	SchemaVersion  int                        `json:"schema_version"`
	GeneratedAt    string                     `json:"generated_at"`
	ResultsDir     string                     `json:"results_dir"`
	DSNProvided    bool                       `json:"dsn_provided"`
	Thresholds     SLOThresholds              `json:"thresholds"`
	Runs           []TierSummary              `json:"runs"`
	Scenarios      map[string]ScenarioSummary `json:"scenarios"`
	Reconciliation *ReconcileSummary          `json:"reconciliation"`
	Capacity       *CapacitySummary           `json:"capacity"`
	Notes          []string                   `json:"notes,omitempty"`
}

type summarizeOptions struct {
	resultsDir   string
	dsn          string
	seedFile     string
	baseURL      string
	reconcile    bool
	sloFile      string
	capacityFile string
	outDir       string
	drainTimeout time.Duration
}

func parseSummarizeOptions(args []string, stderr io.Writer) (summarizeOptions, int) {
	fs := flag.NewFlagSet("summarize", flag.ContinueOnError)
	fs.SetOutput(stderr)
	opts := summarizeOptions{}
	fs.StringVar(&opts.resultsDir, "results-dir", "", "results directory containing runs/*.json (required)")
	fs.StringVar(&opts.dsn, "dsn", "", "PostgreSQL URL for DB-derived metrics (defaults to seed file database_url)")
	fs.StringVar(&opts.seedFile, "seed-file", "", "seed.json path (market id / database / admin token)")
	fs.StringVar(&opts.baseURL, "base-url", "http://127.0.0.1:8090", "market API base URL for --reconcile")
	fs.BoolVar(&opts.reconcile, "reconcile", false, "call the admin on_demand reconciliation endpoint first")
	fs.StringVar(&opts.sloFile, "slo-file", "", "JSON file overriding SLO thresholds")
	fs.StringVar(&opts.capacityFile, "capacity-inputs", "", "JSON file with capacity formula inputs")
	fs.StringVar(&opts.outDir, "out-dir", "", "output directory (default: results-dir)")
	drainRaw := "30s"
	fs.StringVar(&drainRaw, "drain-timeout", drainRaw, "max wait for pending engine/settlement tasks before DB queries and reconcile")
	if err := fs.Parse(args); err != nil {
		return opts, 2
	}
	if strings.TrimSpace(opts.resultsDir) == "" {
		fmt.Fprintln(stderr, "--results-dir is required")
		return opts, 2
	}
	d, err := time.ParseDuration(drainRaw)
	if err != nil || d < 0 {
		fmt.Fprintf(stderr, "invalid --drain-timeout %q\n", drainRaw)
		return opts, 2
	}
	opts.drainTimeout = d
	if opts.outDir == "" {
		opts.outDir = opts.resultsDir
	}
	return opts, 0
}

// waitQuiescent waits until the market has no pending engine commands and no
// pending settlement tasks. Reconcile / settlement-lag queries require a
// drained pipeline; live traffic can otherwise produce transient breaks.
func waitQuiescent(ctx context.Context, pool *pgxpool.Pool, marketID string, timeout time.Duration) error {
	mid, err := uuidParam(marketID)
	if err != nil {
		return err
	}
	deadline := time.Now().Add(timeout)
	for {
		var pending int64
		if err := pool.QueryRow(ctx, `
			SELECT (SELECT COUNT(*) FROM market.engine_commands WHERE market_id=$1 AND status='pending') +
			       (SELECT COUNT(*) FROM market.settlement_tasks WHERE market_id=$1 AND status='pending')`, mid).Scan(&pending); err != nil {
			return err
		}
		if pending == 0 {
			return nil
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("still %d pending engine/settlement task(s) after %s", pending, timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// RunSummarize implements `market-bench summarize`.
func RunSummarize(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	opts, code := parseSummarizeOptions(args, stderr)
	if code != 0 {
		return code
	}
	thresholds, err := loadSLOThresholds(opts.sloFile)
	if err != nil {
		fmt.Fprintf(stderr, "load slo file: %v\n", err)
		return 1
	}
	var seed *SeedFile
	if strings.TrimSpace(opts.seedFile) != "" {
		sf, err := readSeedFile(opts.seedFile)
		if err != nil {
			fmt.Fprintf(stderr, "read seed file: %v\n", err)
			return 1
		}
		seed = &sf
	}
	dsn := strings.TrimSpace(opts.dsn)
	if dsn == "" && seed != nil {
		dsn = seed.DatabaseURL
	}
	marketID := ""
	if seed != nil {
		marketID = seed.MarketID
	}
	var pool *pgxpool.Pool
	if dsn != "" {
		pool, err = benchPool(ctx, dsn)
		if err != nil {
			fmt.Fprintf(stderr, "connect db: %v\n", err)
			return 1
		}
		defer pool.Close()
		if err := pool.Ping(ctx); err != nil {
			fmt.Fprintf(stderr, "ping db: %v\n", err)
			return 1
		}
	}
	summary := &Summary{
		SchemaVersion: schemaVersion,
		GeneratedAt:   formatTime(time.Now()),
		ResultsDir:    opts.resultsDir,
		DSNProvided:   pool != nil,
		Thresholds:    thresholds,
		Scenarios:     map[string]ScenarioSummary{},
	}
	if pool != nil && marketID != "" && opts.drainTimeout > 0 {
		if err := waitQuiescent(ctx, pool, marketID, opts.drainTimeout); err != nil {
			summary.Notes = append(summary.Notes, "pipeline not quiescent before summarize: "+err.Error())
		}
	}

	var reconciliation *ReconcileSummary
	if opts.reconcile {
		if seed == nil {
			fmt.Fprintln(stderr, "--reconcile requires --seed-file")
			return 2
		}
		rec, err := callReconcile(ctx, opts.baseURL, *seed)
		if err != nil {
			reconciliation = &ReconcileSummary{Status: "error", Passed: false, Error: err.Error()}
			summary.Notes = append(summary.Notes, "reconcile call failed: "+err.Error())
		} else {
			reconciliation = rec
		}
	}
	if reconciliation == nil && pool != nil && marketID != "" {
		reconciliation = latestReconciliation(ctx, pool, marketID)
	} else if reconciliation != nil && pool != nil && reconciliation.RunID != "" {
		enrichReconciliation(ctx, pool, reconciliation)
	}
	if reconciliation == nil && pool != nil {
		summary.Notes = append(summary.Notes, "no seed-file market id; reconciliation not queried")
	}
	summary.Reconciliation = reconciliation

	runs, err := loadRawRuns(opts.resultsDir)
	if err != nil {
		fmt.Fprintf(stderr, "load runs: %v\n", err)
		return 1
	}
	if len(runs) == 0 {
		summary.Notes = append(summary.Notes, "no load-http / load-ws result JSON found under runs/")
	}
	for _, g := range runs {
		ts, err := evaluateTier(ctx, pool, marketID, g, thresholds)
		if err != nil {
			fmt.Fprintf(stderr, "evaluate %s/%s: %v\n", g.scenario, g.tier, err)
			return 1
		}
		if g.note != "" {
			ts.Notes = append(ts.Notes, g.note)
		}
		summary.Runs = append(summary.Runs, ts)
	}
	sort.Slice(summary.Runs, func(i, j int) bool {
		if summary.Runs[i].Scenario != summary.Runs[j].Scenario {
			return summary.Runs[i].Scenario < summary.Runs[j].Scenario
		}
		if summary.Runs[i].TierIndex != summary.Runs[j].TierIndex {
			return summary.Runs[i].TierIndex < summary.Runs[j].TierIndex
		}
		return summary.Runs[i].Tier < summary.Runs[j].Tier
	})
	summary.Scenarios = buildScenarios(summary.Runs)

	var capInputs *CapacityInputs
	if strings.TrimSpace(opts.capacityFile) != "" {
		raw, err := os.ReadFile(opts.capacityFile)
		if err != nil {
			fmt.Fprintf(stderr, "read capacity inputs: %v\n", err)
			return 1
		}
		var in CapacityInputs
		if err := json.Unmarshal(raw, &in); err != nil {
			fmt.Fprintf(stderr, "parse capacity inputs: %v\n", err)
			return 1
		}
		capInputs = &in
	}
	summary.Capacity = computeCapacity(capInputs)

	if err := os.MkdirAll(opts.outDir, 0o755); err != nil {
		fmt.Fprintf(stderr, "create out dir: %v\n", err)
		return 1
	}
	jsonPath := filepath.Join(opts.outDir, "summary.json")
	if err := writeJSONFile(jsonPath, summary); err != nil {
		fmt.Fprintf(stderr, "write summary.json: %v\n", err)
		return 1
	}
	mdPath := filepath.Join(opts.outDir, "summary.md")
	if err := os.WriteFile(mdPath, []byte(renderSummaryMarkdown(summary)), 0o644); err != nil {
		fmt.Fprintf(stderr, "write summary.md: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "summarize runs=%d scenarios=%d out=%s out=%s\n", len(summary.Runs), len(summary.Scenarios), jsonPath, mdPath)
	return 0
}

type rawRunGroup struct {
	scenario  string
	tier      string
	tierIndex int
	http      *HTTPResult
	ws        *WSResult
	note      string
}

func loadRawRuns(resultsDir string) ([]*rawRunGroup, error) {
	runsDir := filepath.Join(resultsDir, "runs")
	entries, err := os.ReadDir(runsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	groups := map[string]*rawRunGroup{}
	var order []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(runsDir, e.Name()))
		if err != nil {
			return nil, err
		}
		var head struct {
			Subcommand string `json:"subcommand"`
		}
		if err := json.Unmarshal(raw, &head); err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		var scenario, tier string
		var tierIndex int
		switch head.Subcommand {
		case "load-http":
			var r HTTPResult
			if err := json.Unmarshal(raw, &r); err != nil {
				return nil, fmt.Errorf("%s: %w", e.Name(), err)
			}
			scenario, tier, tierIndex = labelOr(r.Scenario), labelOr(r.Tier), r.TierIndex
			key := scenario + "\x00" + tier
			g := groups[key]
			if g == nil {
				g = &rawRunGroup{scenario: scenario, tier: tier, tierIndex: tierIndex}
				groups[key] = g
				order = append(order, key)
			}
			g.tierIndex = tierIndex
			if g.http != nil {
				if r.EndedAt >= g.http.EndedAt {
					g.note = appendNote(g.note, fmt.Sprintf("superseded http run %s by %s", g.http.RunID, r.RunID))
					g.http = &r
				} else {
					g.note = appendNote(g.note, fmt.Sprintf("superseded http run %s by %s", r.RunID, g.http.RunID))
				}
			} else {
				g.http = &r
			}
		case "load-ws":
			var r WSResult
			if err := json.Unmarshal(raw, &r); err != nil {
				return nil, fmt.Errorf("%s: %w", e.Name(), err)
			}
			scenario, tier, tierIndex = labelOr(r.Scenario), labelOr(r.Tier), r.TierIndex
			key := scenario + "\x00" + tier
			g := groups[key]
			if g == nil {
				g = &rawRunGroup{scenario: scenario, tier: tier, tierIndex: tierIndex}
				groups[key] = g
				order = append(order, key)
			}
			g.tierIndex = tierIndex
			if g.ws != nil {
				if r.EndedAt >= g.ws.EndedAt {
					g.note = appendNote(g.note, fmt.Sprintf("superseded ws run %s by %s", g.ws.RunID, r.RunID))
					g.ws = &r
				} else {
					g.note = appendNote(g.note, fmt.Sprintf("superseded ws run %s by %s", r.RunID, g.ws.RunID))
				}
			} else {
				g.ws = &r
			}
		}
	}
	out := make([]*rawRunGroup, 0, len(groups))
	for _, key := range order {
		out = append(out, groups[key])
	}
	return out, nil
}

func labelOr(v string) string {
	if strings.TrimSpace(v) == "" {
		return "default"
	}
	return v
}

func appendNote(existing, note string) string {
	if existing == "" {
		return note
	}
	if strings.Contains(existing, note) {
		return existing
	}
	return existing + "; " + note
}

func evaluateTier(ctx context.Context, pool *pgxpool.Pool, marketID string, g *rawRunGroup, thresholds SLOThresholds) (TierSummary, error) {
	ts := TierSummary{
		Scenario: g.scenario, Tier: g.tier, TierIndex: g.tierIndex,
		SLO: map[string]SLOStatus{},
	}
	var starts, ends []time.Time
	if g.http != nil {
		ts.HTTPRunID = g.http.RunID
		ts.RunID = g.http.RunID
		ts.HTTP = &HTTPClientSummary{
			Requests: g.http.Requests, LatencyMS: g.http.LatencyMS,
			ActionCounts: g.http.ActionCounts, BusinessRejects: g.http.BusinessRejects,
		}
		if t, ok := parseTimeAny(g.http.StartedAt); ok {
			starts = append(starts, t)
		}
		if t, ok := parseTimeAny(g.http.EndedAt); ok {
			ends = append(ends, t)
		}
	}
	if g.ws != nil {
		ts.WSRunID = g.ws.RunID
		if ts.RunID == "" {
			ts.RunID = g.ws.RunID
		}
		ts.WS = &WSClientSummary{
			Conns: g.ws.Conns, Channels: g.ws.Channels, Messages: g.ws.Messages,
			FanoutMS: g.ws.FanoutMS, ByChannelKind: g.ws.ByChannelKind,
		}
		if t, ok := parseTimeAny(g.ws.StartedAt); ok {
			starts = append(starts, t)
		}
		if t, ok := parseTimeAny(g.ws.EndedAt); ok {
			ends = append(ends, t)
		}
	}
	var start, end time.Time
	if len(starts) > 0 {
		start = starts[0]
		for _, t := range starts[1:] {
			if t.Before(start) {
				start = t
			}
		}
		ts.StartedAt = formatTime(start)
	}
	if len(ends) > 0 {
		end = ends[0]
		for _, t := range ends[1:] {
			if t.After(end) {
				end = t
			}
		}
		ts.EndedAt = formatTime(end)
	}
	if !start.IsZero() && !end.IsZero() && end.After(start) {
		ts.DurationSeconds = roundTo(end.Sub(start).Seconds(), 3)
	}
	if pool != nil && marketID != "" && !start.IsZero() && !end.IsZero() {
		dbStats, err := queryDBStats(ctx, pool, marketID, start, end)
		if err != nil {
			return ts, err
		}
		ts.DB = dbStats
		if ts.DurationSeconds > 0 {
			rates := &ObservedRates{}
			secs := ts.DurationSeconds
			rates.SubmitsPerSec = ratePtr(float64(dbStats.Counts.EngineSubmitCommands)/secs, 2)
			rates.CancelsPerSec = ratePtr(float64(dbStats.Counts.EngineCancelCommands)/secs, 2)
			rates.TradesPerSec = ratePtr(float64(dbStats.Counts.Trades)/secs, 2)
			rates.SettledTradesPerSec = ratePtr(float64(dbStats.Counts.TradesSettled)/secs, 2)
			rates.JournalBytesPerSec = ratePtr(float64(dbStats.Counts.JournalBytes)/secs, 2)
			ts.ObservedRates = rates
		}
	} else if pool == nil {
		ts.Notes = append(ts.Notes, "no dsn / seed-file: DB-derived metrics not computed")
	} else if marketID == "" {
		ts.Notes = append(ts.Notes, "no seed-file market id: DB-derived metrics not computed")
	}
	ts.SLO = evaluateSLO(g.http, g.ws, ts.DB, thresholds)
	ts.Overall = overallStatus(ts.SLO)
	return ts, nil
}

func ratePtr(v float64, digits int) *float64 {
	r := roundTo(v, digits)
	return &r
}

func evaluateSLO(httpRes *HTTPResult, wsRes *WSResult, db *DBStats, th SLOThresholds) map[string]SLOStatus {
	out := map[string]SLOStatus{}
	setMax := func(key string, value *float64, threshold float64, note string) {
		st := SLOStatus{Threshold: threshold, Note: note}
		if value == nil {
			st.Status = "n/a"
			out[key] = st
			return
		}
		v := roundTo(*value, 3)
		st.Value = &v
		if v <= threshold {
			st.Status = "pass"
		} else {
			st.Status = "fail"
		}
		out[key] = st
	}
	var intake, cancelClient *float64
	if httpRes != nil {
		if httpRes.LatencyMS.Submit != nil {
			v := httpRes.LatencyMS.Submit.P99
			intake = &v
		}
		if httpRes.LatencyMS.Cancel != nil {
			v := httpRes.LatencyMS.Cancel.P99
			cancelClient = &v
		}
	}
	setMax("intake_p99_ms", intake, th.IntakeP99MS, "client load-http submit latency (2xx incl. business rejects)")

	var engineP99, cancelDBP99, settleP95, settleP99 *float64
	if db != nil {
		if db.EngineProcessingMS != nil && db.EngineProcessingMS.Count > 0 {
			engineP99 = db.EngineProcessingMS.P99
		}
		if db.CancelEffectiveMS != nil && db.CancelEffectiveMS.Count > 0 {
			cancelDBP99 = db.CancelEffectiveMS.P99
		}
		if db.SettleLagMS != nil && db.SettleLagMS.Count > 0 {
			settleP95 = db.SettleLagMS.P95
			settleP99 = db.SettleLagMS.P99
		}
	}
	setMax("engine_processing_p99_ms", engineP99, th.EngineProcessingP99MS, "engine_commands SUBMIT_ORDER created_at -> done_at; target band 300-500ms, pass uses upper bound")
	var wsP99 *float64
	if wsRes != nil && wsRes.FanoutMS != nil {
		v := wsRes.FanoutMS.P99
		wsP99 = &v
	}
	setMax("ws_fanout_p99_ms", wsP99, th.WSFanoutP99MS, "client receive time - event DB timestamp (same-host clock)")
	setMax("cancel_effective_p99_ms", cancelDBP99, th.CancelEffectiveP99MS, "engine_commands CANCEL_ORDER created_at -> done_at; client cancel p99: "+fmtPtr(cancelClient))
	setMax("settle_lag_p95_ms", settleP95, th.SettleLagP95MS, "trades created_at -> settled_at")
	setMax("settle_lag_p99_ms", settleP99, th.SettleLagP99MS, "trades created_at -> settled_at")

	// Error rate: (http errors + ws connection failures + ws error messages) /
	// (http requests + ws connections requested).
	var errs, total int64
	if httpRes != nil {
		errs += httpRes.Requests.Errors
		total += httpRes.Requests.Total
	}
	if wsRes != nil {
		errs += int64(wsRes.Conns.Failed) + wsRes.Messages.Errors
		total += int64(wsRes.Conns.Requested)
	}
	var errRate *float64
	if total > 0 {
		v := float64(errs) / float64(total)
		errRate = &v
	}
	if errRate == nil {
		out["error_rate"] = SLOStatus{Threshold: th.ErrorRate, Status: "n/a", Note: "business rejects excluded from error_rate"}
	} else {
		v := roundTo(*errRate, 6)
		status := "pass"
		if v >= th.ErrorRate {
			status = "fail"
		}
		out["error_rate"] = SLOStatus{Value: &v, Threshold: th.ErrorRate, Status: status, Note: "business rejects excluded from error_rate"}
	}
	return out
}

func fmtPtr(v *float64) string {
	if v == nil {
		return "n/a"
	}
	return fmt.Sprintf("%.2fms", *v)
}

func fmtNumPtr(v *float64) string {
	if v == nil {
		return "n/a"
	}
	return fmt.Sprintf("%.2f", *v)
}

func overallStatus(slo map[string]SLOStatus) string {
	hasPass, hasFail := false, false
	for _, st := range slo {
		switch st.Status {
		case "pass":
			hasPass = true
		case "fail":
			hasFail = true
		}
	}
	if hasFail {
		return "fail"
	}
	if hasPass {
		return "pass"
	}
	return "incomplete"
}

func buildScenarios(runs []TierSummary) map[string]ScenarioSummary {
	byScenario := map[string][]TierSummary{}
	for _, r := range runs {
		byScenario[r.Scenario] = append(byScenario[r.Scenario], r)
	}
	out := map[string]ScenarioSummary{}
	for scenario, tiers := range byScenario {
		sort.Slice(tiers, func(i, j int) bool {
			if tiers[i].TierIndex != tiers[j].TierIndex {
				return tiers[i].TierIndex < tiers[j].TierIndex
			}
			return tiers[i].Tier < tiers[j].Tier
		})
		ss := ScenarioSummary{SafeRatio: 0.6}
		for _, t := range tiers {
			ss.Tiers = append(ss.Tiers, t.Tier)
		}
		satIdx := -1
		for i, t := range tiers {
			if t.Overall == "fail" {
				satIdx = i
				break
			}
		}
		if satIdx >= 0 {
			ss.SaturationStatus = "observed"
			ss.SaturationTier = tiers[satIdx].Tier
			if satIdx > 0 {
				ss.SafeTier = tiers[satIdx-1].Tier
			}
			ss.Notes = append(ss.Notes, "saturation = first tier with any applicable SLO fail; safe capacity = saturation point x 0.6 (interpolate tier values in report)")
		} else if len(tiers) > 0 {
			ss.SaturationStatus = "none_observed"
			ss.SaturationTier = tiers[len(tiers)-1].Tier
			ss.SafeTier = tiers[len(tiers)-1].Tier
			ss.Notes = append(ss.Notes, "no tier failed; saturation is above the highest tested tier (lower bound only)")
		} else {
			ss.SaturationStatus = "no_data"
		}
		out[scenario] = ss
	}
	return out
}

func queryDBStats(ctx context.Context, pool *pgxpool.Pool, marketID string, start, end time.Time) (*DBStats, error) {
	mid, err := uuidParam(marketID)
	if err != nil {
		return nil, err
	}
	stats := &DBStats{}
	if stats.EngineProcessingMS, err = queryCommandPercentiles(ctx, pool, mid, "SUBMIT_ORDER", start, end); err != nil {
		return nil, err
	}
	if stats.CancelEffectiveMS, err = queryCommandPercentiles(ctx, pool, mid, "CANCEL_ORDER", start, end); err != nil {
		return nil, err
	}
	if stats.SettleLagMS, err = querySettleLag(ctx, pool, mid, start, end); err != nil {
		return nil, err
	}
	counts := &stats.Counts
	if err := pool.QueryRow(ctx, `
		SELECT COUNT(*), COUNT(*) FILTER (WHERE status='REJECTED'),
		       COUNT(*) FILTER (WHERE status IN ('CANCELLED','EXPIRED'))
		FROM market.orders
		WHERE market_id=$1 AND created_at >= $2 AND created_at <= $3`, mid, start, end).
		Scan(&counts.OrdersSubmitted, &counts.OrdersRejected, &counts.OrdersCancelled); err != nil {
		return nil, err
	}
	var unsettled int64
	if err := pool.QueryRow(ctx, `
		SELECT COUNT(*), COUNT(*) FILTER (WHERE settled_at IS NULL)
		FROM market.trades
		WHERE market_id=$1 AND created_at >= $2 AND created_at <= $3`, mid, start, end).
		Scan(&counts.Trades, &unsettled); err != nil {
		return nil, err
	}
	counts.TradesSettled = counts.Trades - unsettled
	if err := pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.order_fills f
		JOIN market.trades t ON t.id = f.trade_id
		WHERE t.market_id=$1 AND f.created_at >= $2 AND f.created_at <= $3`, mid, start, end).
		Scan(&counts.OrderFills); err != nil {
		return nil, err
	}
	if err := pool.QueryRow(ctx, `
		SELECT COUNT(*), COALESCE(SUM(octet_length(payload::text)), 0)
		FROM market.engine_journal
		WHERE market_id=$1 AND created_at >= $2 AND created_at <= $3`, mid, start, end).
		Scan(&counts.JournalEntries, &counts.JournalBytes); err != nil {
		return nil, err
	}
	if err := pool.QueryRow(ctx, `
		SELECT COUNT(*) FILTER (WHERE command_type='SUBMIT_ORDER'),
		       COUNT(*) FILTER (WHERE command_type='CANCEL_ORDER')
		FROM market.engine_commands
		WHERE market_id=$1 AND created_at >= $2 AND created_at <= $3`, mid, start, end).
		Scan(&counts.EngineSubmitCommands, &counts.EngineCancelCommands); err != nil {
		return nil, err
	}
	if dur := end.Sub(start).Seconds(); dur > 0 {
		rate := roundTo(float64(counts.JournalBytes)/dur, 2)
		stats.JournalBytesPerSec = &rate
	}
	return stats, nil
}

func queryCommandPercentiles(ctx context.Context, pool *pgxpool.Pool, mid pgtype.UUID, cmdType string, start, end time.Time) (*DBPercentiles, error) {
	var p50, p95, p99 pgtype.Float8
	var count int64
	if err := pool.QueryRow(ctx, `
		SELECT percentile_cont(0.5) WITHIN GROUP (ORDER BY EXTRACT(EPOCH FROM (done_at - created_at)) * 1000),
		       percentile_cont(0.95) WITHIN GROUP (ORDER BY EXTRACT(EPOCH FROM (done_at - created_at)) * 1000),
		       percentile_cont(0.99) WITHIN GROUP (ORDER BY EXTRACT(EPOCH FROM (done_at - created_at)) * 1000),
		       COUNT(*)
		FROM market.engine_commands
		WHERE market_id=$1 AND command_type=$2
		  AND created_at >= $3 AND created_at <= $4
		  AND done_at IS NOT NULL AND status='done'`, mid, cmdType, start, end).
		Scan(&p50, &p95, &p99, &count); err != nil {
		return nil, err
	}
	out := &DBPercentiles{Count: count, Note: "engine_commands.created_at -> done_at; PG now() is transaction start time (approximation)"}
	if count > 0 {
		out.P50 = f8Ptr(p50, 3)
		out.P95 = f8Ptr(p95, 3)
		out.P99 = f8Ptr(p99, 3)
	}
	return out, nil
}

func querySettleLag(ctx context.Context, pool *pgxpool.Pool, mid pgtype.UUID, start, end time.Time) (*SettleLagStats, error) {
	var p50, p95, p99 pgtype.Float8
	var count, unsettled int64
	if err := pool.QueryRow(ctx, `
		SELECT percentile_cont(0.5) WITHIN GROUP (ORDER BY EXTRACT(EPOCH FROM (settled_at - created_at)) * 1000),
		       percentile_cont(0.95) WITHIN GROUP (ORDER BY EXTRACT(EPOCH FROM (settled_at - created_at)) * 1000),
		       percentile_cont(0.99) WITHIN GROUP (ORDER BY EXTRACT(EPOCH FROM (settled_at - created_at)) * 1000),
		       COUNT(*), COUNT(*) FILTER (WHERE settled_at IS NULL)
		FROM market.trades
		WHERE market_id=$1 AND created_at >= $2 AND created_at <= $3`, mid, start, end).
		Scan(&p50, &p95, &p99, &count, &unsettled); err != nil {
		return nil, err
	}
	return &SettleLagStats{
		P50: f8Ptr(p50, 3), P95: f8Ptr(p95, 3), P99: f8Ptr(p99, 3),
		Count: count, Unsettled: unsettled,
	}, nil
}

func f8Ptr(v pgtype.Float8, digits int) *float64 {
	if !v.Valid {
		return nil
	}
	r := roundTo(v.Float64, digits)
	return &r
}

func callReconcile(ctx context.Context, baseURL string, seed SeedFile) (*ReconcileSummary, error) {
	url := strings.TrimRight(baseURL, "/") + "/api/v1/admin/market/markets/" + seed.MarketID + "/reconcile"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader([]byte(`{}`)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+seed.AdminToken)
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 120 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("reconcile HTTP %d: %s", resp.StatusCode, truncateString(strings.TrimSpace(string(body)), 200))
	}
	var res marketpg.ReconcileResult
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, fmt.Errorf("parse reconcile response: %w", err)
	}
	status := "failed"
	if res.Passed && len(res.Breaks) == 0 {
		status = "passed"
	}
	return &ReconcileSummary{RunID: res.RunID, Status: status, Passed: status == "passed", Breaks: len(res.Breaks)}, nil
}

func latestReconciliation(ctx context.Context, pool *pgxpool.Pool, marketID string) *ReconcileSummary {
	mid, err := uuidParam(marketID)
	if err != nil {
		return nil
	}
	var id, status string
	err = pool.QueryRow(ctx, `
		SELECT id::text, status FROM market.reconciliation_runs
		WHERE market_id=$1 ORDER BY started_at DESC, id DESC LIMIT 1`, mid).Scan(&id, &status)
	if err != nil {
		return &ReconcileSummary{Status: "missing", Passed: false}
	}
	rec := &ReconcileSummary{RunID: id, Status: status}
	enrichReconciliation(ctx, pool, rec)
	return rec
}

func enrichReconciliation(ctx context.Context, pool *pgxpool.Pool, rec *ReconcileSummary) {
	rid, err := uuidParam(rec.RunID)
	if err != nil {
		return
	}
	var status string
	var breaks int64
	if err := pool.QueryRow(ctx, `SELECT status FROM market.reconciliation_runs WHERE id=$1`, rid).Scan(&status); err == nil {
		rec.Status = status
	}
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.reconciliation_breaks WHERE run_id=$1`, rid).Scan(&breaks); err == nil {
		rec.Breaks = int(breaks)
	}
	rec.Passed = rec.Status == "passed" && rec.Breaks == 0
}

func renderSummaryMarkdown(s *Summary) string {
	var b strings.Builder
	b.WriteString("# P6-Sm S3a benchmark summary\n\n")
	fmt.Fprintf(&b, "- generated_at: %s\n", s.GeneratedAt)
	fmt.Fprintf(&b, "- results_dir: %s\n", s.ResultsDir)
	fmt.Fprintf(&b, "- dsn_provided: %v\n", s.DSNProvided)
	fmt.Fprintf(&b, "- thresholds: intake_p99_ms=%g engine_processing_p99_ms=%g ws_fanout_p99_ms=%g cancel_effective_p99_ms=%g settle_lag_p95_ms=%g settle_lag_p99_ms=%g error_rate=%g\n\n",
		s.Thresholds.IntakeP99MS, s.Thresholds.EngineProcessingP99MS, s.Thresholds.WSFanoutP99MS,
		s.Thresholds.CancelEffectiveP99MS, s.Thresholds.SettleLagP95MS, s.Thresholds.SettleLagP99MS, s.Thresholds.ErrorRate)

	b.WriteString("## SLO 对照\n\n")
	b.WriteString("| scenario | tier | metric | value | threshold | status | note |\n|---|---|---|---:|---:|---|---|\n")
	metricOrder := []string{
		"intake_p99_ms", "engine_processing_p99_ms", "cancel_effective_p99_ms", "ws_fanout_p99_ms",
		"settle_lag_p95_ms", "settle_lag_p99_ms", "error_rate",
	}
	for _, r := range s.Runs {
		for _, m := range metricOrder {
			st, ok := r.SLO[m]
			if !ok {
				continue
			}
			outVal := "n/a"
			if st.Value != nil {
				outVal = fmt.Sprintf("%.3f", *st.Value)
			}
			fmt.Fprintf(&b, "| %s | %s | %s | %s | %g | %s | %s |\n",
				r.Scenario, r.Tier, m, outVal, st.Threshold, st.Status, st.Note)
		}
	}
	b.WriteString("\n## 饱和点与安全档位\n\n")
	b.WriteString("| scenario | tiers | saturation_tier | status | safe_ratio | safe_tier | notes |\n|---|---|---|---|---:|---|---|\n")
	scenarios := make([]string, 0, len(s.Scenarios))
	for k := range s.Scenarios {
		scenarios = append(scenarios, k)
	}
	sort.Strings(scenarios)
	for _, k := range scenarios {
		sc := s.Scenarios[k]
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %.2f | %s | %s |\n",
			k, strings.Join(sc.Tiers, ","), sc.SaturationTier, sc.SaturationStatus, sc.SafeRatio, sc.SafeTier, strings.Join(sc.Notes, "; "))
	}
	b.WriteString("\n## 数据库派生与观测速率\n\n")
	b.WriteString("| scenario | tier | engine_p99_ms | cancel_db_p99_ms | settle_p95_ms | settle_p99_ms | trades | unsettled | engine_submits/s | trades/s | settled/s | journal_bytes/s |\n|---|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|\n")
	for _, r := range s.Runs {
		row := []string{r.Scenario, r.Tier, "n/a", "n/a", "n/a", "n/a", "0", "0", "n/a", "n/a", "n/a", "n/a"}
		if r.DB != nil {
			if r.DB.EngineProcessingMS != nil && r.DB.EngineProcessingMS.P99 != nil {
				row[2] = fmt.Sprintf("%.3f", *r.DB.EngineProcessingMS.P99)
			}
			if r.DB.CancelEffectiveMS != nil && r.DB.CancelEffectiveMS.P99 != nil {
				row[3] = fmt.Sprintf("%.3f", *r.DB.CancelEffectiveMS.P99)
			}
			if r.DB.SettleLagMS != nil {
				if r.DB.SettleLagMS.P95 != nil {
					row[4] = fmt.Sprintf("%.3f", *r.DB.SettleLagMS.P95)
				}
				if r.DB.SettleLagMS.P99 != nil {
					row[5] = fmt.Sprintf("%.3f", *r.DB.SettleLagMS.P99)
				}
				row[6] = fmt.Sprintf("%d", r.DB.SettleLagMS.Count)
				row[7] = fmt.Sprintf("%d", r.DB.SettleLagMS.Unsettled)
			}
			if r.ObservedRates != nil {
				if r.ObservedRates.SubmitsPerSec != nil {
					row[8] = fmt.Sprintf("%.2f", *r.ObservedRates.SubmitsPerSec)
				}
				if r.ObservedRates.TradesPerSec != nil {
					row[9] = fmt.Sprintf("%.2f", *r.ObservedRates.TradesPerSec)
				}
				if r.ObservedRates.SettledTradesPerSec != nil {
					row[10] = fmt.Sprintf("%.2f", *r.ObservedRates.SettledTradesPerSec)
				}
				if r.ObservedRates.JournalBytesPerSec != nil {
					row[11] = fmt.Sprintf("%.2f", *r.ObservedRates.JournalBytesPerSec)
				}
			}
		}
		fmt.Fprintf(&b, "| %s |\n", strings.Join(row, " | "))
	}
	b.WriteString("\n## 对账\n\n")
	if s.Reconciliation == nil {
		b.WriteString("- not evaluated (no --reconcile and no dsn/seed-file)\n")
	} else {
		fmt.Fprintf(&b, "- run_id: %s / status: %s / passed: %v / breaks: %d", s.Reconciliation.RunID, s.Reconciliation.Status, s.Reconciliation.Passed, s.Reconciliation.Breaks)
		if s.Reconciliation.Error != "" {
			fmt.Fprintf(&b, " / error: %s", s.Reconciliation.Error)
		}
		b.WriteString("\n")
	}
	b.WriteString("\n## 容量公式（N_ai_max）\n\n")
	if s.Capacity == nil {
		b.WriteString("- not computed\n")
	} else {
		fmt.Fprintf(&b, "- alpha: %g\n", s.Capacity.Alpha)
		fmt.Fprintf(&b, "- n_ai_max_order: %s\n", fmtNumPtr(s.Capacity.NAIMaxOrder))
		fmt.Fprintf(&b, "- n_ai_max_settle: %s\n", fmtNumPtr(s.Capacity.NAIMaxSettle))
		fmt.Fprintf(&b, "- n_ai_max: %s\n", fmtNumPtr(s.Capacity.NAIMax))
		for _, n := range s.Capacity.Notes {
			fmt.Fprintf(&b, "- note: %s\n", n)
		}
	}
	if len(s.Notes) > 0 {
		b.WriteString("\n## Notes\n\n")
		for _, n := range s.Notes {
			fmt.Fprintf(&b, "- %s\n", n)
		}
	}
	for _, r := range s.Runs {
		if len(r.Notes) > 0 {
			fmt.Fprintf(&b, "- %s/%s: %s\n", r.Scenario, r.Tier, strings.Join(r.Notes, "; "))
		}
	}
	return b.String()
}
