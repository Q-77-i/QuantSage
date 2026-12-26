package bench

import (
	"context"
	"flag"
	"fmt"
	"io"
	"runtime"
	"time"

	"quantsage/market/internal/domain"
	"quantsage/market/internal/engine"
)

type microOptions struct {
	orders  int
	depth   int
	symbols int
	mode    string
	out     string
	runID   string
}

// MicroResult is the JSON output of `market-bench micro`.
type MicroResult struct {
	RunMeta
	Mode               string   `json:"mode"`
	Orders             int      `json:"orders"`
	Depth              int      `json:"depth"`
	Symbols            int      `json:"symbols"`
	OrdersPerSec       float64  `json:"orders_per_sec"`
	NSPerOrder         float64  `json:"ns_per_order"`
	P50NS              float64  `json:"p50_ns"`
	P99NS              float64  `json:"p99_ns"`
	AllocsPerOrder     float64  `json:"allocs_per_order"`
	AllocBytesPerOrder float64  `json:"alloc_bytes_per_order"`
	Trades             int64    `json:"trades"`
	SnapshotBytes      int      `json:"snapshot_bytes"`
	SnapshotMS         float64  `json:"snapshot_ms"`
	UncrossMS          *float64 `json:"uncross_ms,omitempty"`
}

func parseMicroOptions(args []string, stderr io.Writer) (microOptions, int) {
	fs := flag.NewFlagSet("micro", flag.ContinueOnError)
	fs.SetOutput(stderr)
	opts := microOptions{}
	fs.IntVar(&opts.orders, "orders", 100000, "measured commands / resting orders (snapshot mode)")
	fs.IntVar(&opts.depth, "depth", 5, "book depth (price levels per side, 1..100)")
	fs.IntVar(&opts.symbols, "symbols", 1, "number of symbols (1..100)")
	fs.StringVar(&opts.mode, "mode", "continuous", "workload: continuous|rest|auction|snapshot")
	fs.StringVar(&opts.out, "out", "", "result JSON output path (required)")
	fs.StringVar(&opts.runID, "run-id", "", "run id (default derived)")
	if err := fs.Parse(args); err != nil {
		return opts, 2
	}
	if opts.orders < 1 {
		fmt.Fprintln(stderr, "--orders must be >= 1")
		return opts, 2
	}
	if opts.depth < 1 || opts.depth > 100 {
		fmt.Fprintln(stderr, "--depth must be within 1..100")
		return opts, 2
	}
	if opts.symbols < 1 || opts.symbols > 100 {
		fmt.Fprintln(stderr, "--symbols must be within 1..100")
		return opts, 2
	}
	switch opts.mode {
	case "continuous", "rest", "auction", "snapshot":
	default:
		fmt.Fprintln(stderr, "--mode must be continuous, rest, auction or snapshot")
		return opts, 2
	}
	if opts.out == "" {
		fmt.Fprintln(stderr, "--out is required")
		return opts, 2
	}
	return opts, 0
}

func benchSymbolConfigs(n int) []engine.SymbolConfig {
	out := make([]engine.SymbolConfig, 0, n)
	for i := 0; i < n; i++ {
		sym := fmt.Sprintf("600%03d", i+1)
		band, _ := domain.LimitBandFor(sym, false, 1000)
		out = append(out, engine.SymbolConfig{
			Symbol: sym, PrevCloseCents: 1000, LimitUpCents: band.UpCents, LimitDownCents: band.DownCents,
		})
	}
	return out
}

const benchTradeDate = "2027-01-04"

func newBenchEngine(symbols []engine.SymbolConfig, phase engine.Phase) (*engine.Engine, error) {
	return engine.NewEngine(engine.Config{
		TradeDate: domain.Date(benchTradeDate), InitialPhase: phase, Symbols: symbols,
	})
}

func benchSubmit(orderID, clientID, account, symbol string, side domain.Side, orderType domain.OrderType, tif domain.TIF, price, qty int64) engine.Command {
	return engine.Command{
		Type: engine.CommandSubmitOrder,
		Order: engine.SubmitOrder{
			OrderID: orderID, ClientOrderID: clientID, AccountID: account, Symbol: symbol,
			Side: side, Type: orderType, TIF: tif, PriceCents: price, Qty: qty,
		},
	}
}

func benchCancel(orderID string) engine.Command {
	return engine.Command{Type: engine.CommandCancelOrder, OrderID: orderID}
}

// seedBenchBook rests --depth huge passive levels on both sides of every
// symbol from a distinct maker account so taker orders never self-trade.
func seedBenchBook(e *engine.Engine, syms []engine.SymbolConfig, depth int) error {
	for _, sc := range syms {
		for lvl := 1; lvl <= depth; lvl++ {
			bidPrice := int64(1000 - lvl)
			askPrice := int64(1000 + lvl - 1)
			buyCmd := benchSubmit(fmt.Sprintf("seed-%s-b-%d", sc.Symbol, lvl), fmt.Sprintf("seed-c-%s-b-%d", sc.Symbol, lvl),
				"bench-maker", sc.Symbol, domain.SideBuy, domain.OrderTypeLimit, domain.TIFDay, bidPrice, 1_000_000_000)
			if _, err := e.ProcessCommand(buyCmd); err != nil {
				return err
			}
			sellCmd := benchSubmit(fmt.Sprintf("seed-%s-s-%d", sc.Symbol, lvl), fmt.Sprintf("seed-c-%s-s-%d", sc.Symbol, lvl),
				"bench-maker", sc.Symbol, domain.SideSell, domain.OrderTypeLimit, domain.TIFDay, askPrice, 1_000_000_000)
			if _, err := e.ProcessCommand(sellCmd); err != nil {
				return err
			}
		}
	}
	return nil
}

type microAccum struct {
	durations []float64 // nanoseconds
	trades    int64
	ms1, ms2  runtime.MemStats
}

func (a *microAccum) beginAlloc() { runtime.ReadMemStats(&a.ms1) }
func (a *microAccum) endAlloc()   { runtime.ReadMemStats(&a.ms2) }

func (a *microAccum) run(cmd engine.Command, e *engine.Engine) error {
	t0 := time.Now()
	res, err := e.ProcessCommand(cmd)
	d := time.Since(t0).Nanoseconds()
	if err != nil {
		return err
	}
	a.durations = append(a.durations, float64(d))
	a.trades += int64(len(res.Trades))
	return nil
}

// RunMicro implements `market-bench micro`.
func RunMicro(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	opts, code := parseMicroOptions(args, stderr)
	if code != 0 {
		return code
	}
	runID := opts.runID
	if runID == "" {
		runID = newRunID("micro")
	}
	syms := benchSymbolConfigs(opts.symbols)
	started := time.Now().UTC()
	acc := &microAccum{durations: make([]float64, 0, opts.orders)}
	var uncrossMS *float64
	var snapshotBytes int
	var snapshotMS float64

	switch opts.mode {
	case "continuous":
		e, err := newBenchEngine(syms, engine.PhaseContinuous)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		if err := seedBenchBook(e, syms, opts.depth); err != nil {
			fmt.Fprintf(stderr, "seed book: %v\n", err)
			return 1
		}
		acc.beginAlloc()
		for i := 0; i < opts.orders; i++ {
			side := domain.SideBuy
			acct := "bench-buyer"
			if i%2 == 1 {
				side = domain.SideSell
				acct = "bench-seller"
			}
			sym := syms[i%len(syms)].Symbol
			cmd := benchSubmit(fmt.Sprintf("mkt-%d", i), fmt.Sprintf("mkt-c-%d", i), acct, sym,
				side, domain.OrderTypeMarket, domain.TIFIOC, 0, 100)
			if err := acc.run(cmd, e); err != nil {
				fmt.Fprintf(stderr, "command %d: %v\n", i, err)
				return 1
			}
		}
		acc.endAlloc()
		sb, sms, err := measureSnapshot(e)
		if err != nil {
			fmt.Fprintf(stderr, "snapshot: %v\n", err)
			return 1
		}
		snapshotBytes, snapshotMS = sb, sms
	case "rest":
		e, err := newBenchEngine(syms, engine.PhaseContinuous)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		if err := seedBenchBook(e, syms, opts.depth); err != nil {
			fmt.Fprintf(stderr, "seed book: %v\n", err)
			return 1
		}
		lastOrderID := ""
		acc.beginAlloc()
		for i := 0; i < opts.orders; i++ {
			if i%2 == 0 {
				idx := i / 2
				side := domain.SideBuy
				price := int64(950)
				if idx%2 == 1 {
					side = domain.SideSell
					price = 1050
				}
				sym := syms[idx%len(syms)].Symbol
				orderID := fmt.Sprintf("rest-%d", idx)
				cmd := benchSubmit(orderID, fmt.Sprintf("rest-c-%d", idx), "bench-rest", sym,
					side, domain.OrderTypeLimit, domain.TIFDay, price, 100)
				if err := acc.run(cmd, e); err != nil {
					fmt.Fprintf(stderr, "command %d: %v\n", i, err)
					return 1
				}
				lastOrderID = orderID
			} else {
				if err := acc.run(benchCancel(lastOrderID), e); err != nil {
					fmt.Fprintf(stderr, "cancel %d: %v\n", i, err)
					return 1
				}
			}
		}
		acc.endAlloc()
		sb, sms, err := measureSnapshot(e)
		if err != nil {
			fmt.Fprintf(stderr, "snapshot: %v\n", err)
			return 1
		}
		snapshotBytes, snapshotMS = sb, sms
	case "auction":
		e, err := newBenchEngine(syms, engine.PhaseOpeningAuction)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		acc.beginAlloc()
		for i := 0; i < opts.orders; i++ {
			side := domain.SideBuy
			acct := "bench-buyer"
			price := int64(1000 + i%5)
			if i%2 == 1 {
				side = domain.SideSell
				acct = "bench-seller"
				price = int64(1000 - i%5)
			}
			sym := syms[i%len(syms)].Symbol
			cmd := benchSubmit(fmt.Sprintf("auc-%d", i), fmt.Sprintf("auc-c-%d", i), acct, sym,
				side, domain.OrderTypeLimit, domain.TIFDay, price, 100)
			if err := acc.run(cmd, e); err != nil {
				fmt.Fprintf(stderr, "command %d: %v\n", i, err)
				return 1
			}
		}
		acc.endAlloc()
		t0 := time.Now()
		res, err := e.ProcessCommand(engine.Command{Type: engine.CommandSessionPhase, Phase: engine.PhaseContinuous})
		ms := float64(time.Since(t0)) / float64(time.Millisecond)
		if err != nil {
			fmt.Fprintf(stderr, "uncross: %v\n", err)
			return 1
		}
		uncrossMS = &ms
		acc.trades += int64(len(res.Trades))
		sb, sms, err := measureSnapshot(e)
		if err != nil {
			fmt.Fprintf(stderr, "snapshot: %v\n", err)
			return 1
		}
		snapshotBytes, snapshotMS = sb, sms
	case "snapshot":
		e, err := newBenchEngine(syms, engine.PhaseContinuous)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		acc.beginAlloc()
		for i := 0; i < opts.orders; i++ {
			side := domain.SideBuy
			price := int64(1000 - (i/2)%opts.depth - 1)
			if i%2 == 1 {
				side = domain.SideSell
				price = int64(1000 + (i/2)%opts.depth)
			}
			sym := syms[(i/2)%len(syms)].Symbol
			cmd := benchSubmit(fmt.Sprintf("snap-%d", i), fmt.Sprintf("snap-c-%d", i), "bench-rest", sym,
				side, domain.OrderTypeLimit, domain.TIFDay, price, 100)
			if err := acc.run(cmd, e); err != nil {
				fmt.Fprintf(stderr, "command %d: %v\n", i, err)
				return 1
			}
		}
		acc.endAlloc()
		sb, sms, err := measureSnapshot(e)
		if err != nil {
			fmt.Fprintf(stderr, "snapshot: %v\n", err)
			return 1
		}
		snapshotBytes, snapshotMS = sb, sms
	}

	ended := time.Now().UTC()
	stats := summarizeSamples(acc.durations)
	totalNS := 0.0
	for _, d := range acc.durations {
		totalNS += d
	}
	var p50, p99, ordersPerSec, nsPerOrder float64
	if stats != nil {
		p50, p99 = stats.P50, stats.P99
	}
	if totalNS > 0 {
		ordersPerSec = float64(len(acc.durations)) / (totalNS / 1e9)
		nsPerOrder = totalNS / float64(len(acc.durations))
	}
	allocsPerOrder := 0.0
	allocBytesPerOrder := 0.0
	if opts.orders > 0 {
		allocsPerOrder = float64(acc.ms2.Mallocs-acc.ms1.Mallocs) / float64(opts.orders)
		allocBytesPerOrder = float64(acc.ms2.TotalAlloc-acc.ms1.TotalAlloc) / float64(opts.orders)
	}

	meta := newRunMeta("micro", runID, "", "", 0)
	meta.StartedAt = formatTime(started)
	meta.EndedAt = formatTime(ended)
	meta.DurationSeconds = roundTo(ended.Sub(started).Seconds(), 3)
	meta.Config = map[string]any{"mode": opts.mode, "orders": opts.orders, "depth": opts.depth, "symbols": opts.symbols}
	result := MicroResult{
		RunMeta: meta, Mode: opts.mode, Orders: opts.orders, Depth: opts.depth, Symbols: opts.symbols,
		OrdersPerSec: roundTo(ordersPerSec, 1), NSPerOrder: roundTo(nsPerOrder, 1),
		P50NS: roundTo(p50, 1), P99NS: roundTo(p99, 1),
		AllocsPerOrder: roundTo(allocsPerOrder, 2), AllocBytesPerOrder: roundTo(allocBytesPerOrder, 2),
		Trades: acc.trades, SnapshotBytes: snapshotBytes, SnapshotMS: roundTo(snapshotMS, 3), UncrossMS: roundPtr(uncrossMS, 3),
	}
	if err := writeJSONFile(opts.out, result); err != nil {
		fmt.Fprintf(stderr, "write result: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "micro mode=%s orders=%d orders/s=%.0f p50_ns=%.0f p99_ns=%.0f snapshot_bytes=%d out=%s\n",
		opts.mode, opts.orders, result.OrdersPerSec, result.P50NS, result.P99NS, snapshotBytes, opts.out)
	return 0
}

func measureSnapshot(e *engine.Engine) (int, float64, error) {
	t0 := time.Now()
	snap, err := e.Snapshot()
	ms := float64(time.Since(t0)) / float64(time.Millisecond)
	if err != nil {
		return 0, 0, err
	}
	return len(snap), ms, nil
}
