package bench

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type loadHTTPOptions struct {
	seedFile     string
	baseURL      string
	scenario     string
	tier         string
	tierIndex    int
	runID        string
	concurrency  int
	rate         float64
	duration     time.Duration
	accounts     int
	symbols      int
	qty          int64
	buyRatio     float64
	cancelRatio  float64
	marketRatio  float64
	readRatio    float64
	priceMode    string
	offsetBps    int
	seed         int64
	thinkMS      int
	burstMult    float64
	burstSeconds float64
	out          string
}

type submitOrderReq struct {
	ClientOrderID string `json:"client_order_id"`
	Symbol        string `json:"symbol"`
	Side          string `json:"side"`
	OrderType     string `json:"order_type"`
	TIF           string `json:"tif"`
	Price         *int64 `json:"price,omitempty"`
	Qty           int64  `json:"qty"`
}

type submitOrderResp struct {
	OrderID    string `json:"order_id"`
	Status     string `json:"status"`
	RejectCode string `json:"reject_code"`
}

type apiErrorResp struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// HTTPLatency groups client-observed latency summaries by action kind.
type HTTPLatency struct {
	Submit *LatencyStats `json:"submit"`
	Cancel *LatencyStats `json:"cancel"`
	Read   *LatencyStats `json:"read"`
}

// HTTPRequests summarizes request outcomes. Business rejects are HTTP 2xx
// responses with an order status REJECTED (or 409 ORDER_NOT_CANCELABLE on
// cancel); they count in latency and load volume but not in error_rate.
type HTTPRequests struct {
	Total           int64            `json:"total"`
	ByStatus        map[string]int64 `json:"by_status"`
	Errors          int64            `json:"errors"`
	ErrorRate       float64          `json:"error_rate"`
	BusinessRejects int64            `json:"business_rejects"`
	Submit          int64            `json:"submit"`
	Cancel          int64            `json:"cancel"`
	Read            int64            `json:"read"`
}

// HTTPSecBucket is one second of the load timeline.
type HTTPSecBucket struct {
	Second          int   `json:"second"`
	Submit          int64 `json:"submit"`
	Cancel          int64 `json:"cancel"`
	Read            int64 `json:"read"`
	Errors          int64 `json:"errors"`
	BusinessRejects int64 `json:"business_rejects"`
}

// HTTPResult is the JSON output of `market-bench load http`.
type HTTPResult struct {
	RunMeta
	Requests        HTTPRequests     `json:"requests"`
	LatencyMS       HTTPLatency      `json:"latency_ms"`
	ActionCounts    map[string]int64 `json:"action_counts"`
	BusinessRejects map[string]int64 `json:"business_rejects"`
	ErrorsByStatus  map[string]int64 `json:"errors_by_status"`
	PerSecond       []HTTPSecBucket  `json:"per_second"`
}

type benchAccount struct {
	human  SeedHuman
	mu     sync.Mutex
	orders []string
}

func (a *benchAccount) addOrder(id string) {
	a.mu.Lock()
	a.orders = append(a.orders, id)
	if len(a.orders) > 20000 {
		a.orders = append([]string(nil), a.orders[len(a.orders)-10000:]...)
	}
	a.mu.Unlock()
}

func (a *benchAccount) takeOrder(rng *rand.Rand) (string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.orders) == 0 {
		return "", false
	}
	idx := rng.Intn(len(a.orders))
	id := a.orders[idx]
	a.orders[idx] = a.orders[len(a.orders)-1]
	a.orders = a.orders[:len(a.orders)-1]
	return id, true
}

type secCounts struct {
	submit, cancel, read, errors, businessRejects int64
}

type loadHTTPState struct {
	mu              sync.Mutex
	total           int64
	byStatus        map[string]int64
	errors          int64
	businessRejects int64
	actions         map[string]int64
	rejectCodes     map[string]int64
	errStatus       map[string]int64
	submitSamples   []float64
	cancelSamples   []float64
	readSamples     []float64
	buckets         []secCounts
	start           time.Time
}

func (s *loadHTTPState) record(kind string, durMS float64, statusCode int, outcome, rejectCode string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.total++
	statusKey := strconv.Itoa(statusCode)
	if statusCode == 0 {
		statusKey = "transport"
	}
	s.byStatus[statusKey]++
	s.actions[kind]++
	if outcome == "business_reject" {
		s.businessRejects++
		if rejectCode == "" {
			rejectCode = "BUSINESS_REJECT"
		}
		s.rejectCodes[rejectCode]++
	}
	if outcome == "error" {
		s.errors++
		s.errStatus[statusKey]++
	}
	switch kind {
	case "submit":
		s.submitSamples = append(s.submitSamples, durMS)
	case "cancel":
		s.cancelSamples = append(s.cancelSamples, durMS)
	case "read":
		s.readSamples = append(s.readSamples, durMS)
	}
	idx := int(time.Since(s.start).Seconds())
	if idx < 0 {
		idx = 0
	}
	if idx >= len(s.buckets) {
		idx = len(s.buckets) - 1
	}
	if idx >= 0 && len(s.buckets) > 0 {
		b := &s.buckets[idx]
		switch kind {
		case "submit":
			b.submit++
		case "cancel":
			b.cancel++
		case "read":
			b.read++
		}
		if outcome == "business_reject" {
			b.businessRejects++
		}
		if outcome == "error" {
			b.errors++
		}
	}
}

type loadHTTPRunner struct {
	opts     loadHTTPOptions
	seed     SeedFile
	accounts []*benchAccount
	symbols  []SeedSymbol
	client   *http.Client
	state    *loadHTTPState
	seq      atomic.Uint64
	acctSeq  atomic.Uint64
	shortID  string
}

func parseLoadHTTPOptions(args []string, stderr io.Writer) (loadHTTPOptions, int) {
	fs := flag.NewFlagSet("load http", flag.ContinueOnError)
	fs.SetOutput(stderr)
	opts := loadHTTPOptions{}
	durationRaw := "10s"
	fs.StringVar(&opts.seedFile, "seed-file", "", "seed.json path (required)")
	fs.StringVar(&opts.baseURL, "base-url", "http://127.0.0.1:8090", "market API base URL")
	fs.StringVar(&opts.scenario, "scenario", "default", "scenario label")
	fs.StringVar(&opts.tier, "tier", "default", "tier label")
	fs.IntVar(&opts.tierIndex, "tier-index", 0, "numeric tier order")
	fs.StringVar(&opts.runID, "run-id", "", "run id (default derived)")
	fs.IntVar(&opts.concurrency, "concurrency", 1, "workers (closed loop) or max in-flight (open loop)")
	fs.Float64Var(&opts.rate, "rate", 0, "open-loop target actions/s; 0 = closed loop")
	fs.StringVar(&durationRaw, "duration", durationRaw, "load duration (Go duration string)")
	fs.IntVar(&opts.accounts, "accounts", 0, "number of seed human accounts to use (0 = all)")
	fs.IntVar(&opts.symbols, "symbols", 0, "number of seed symbols to use (0 = all)")
	fs.Int64Var(&opts.qty, "qty", 100, "order quantity in shares (multiple of 100)")
	fs.Float64Var(&opts.buyRatio, "buy-ratio", 0.5, "probability that a submit is a buy (0..1; 1.0 = buy-only)")
	fs.Float64Var(&opts.cancelRatio, "cancel-ratio", 0, "share of actions that cancel an open order (0..1)")
	fs.Float64Var(&opts.marketRatio, "market-ratio", 0, "share of submits sent as market IOC (0..1)")
	fs.Float64Var(&opts.readRatio, "read-ratio", 0, "share of actions that issue read requests (0..1)")
	fs.StringVar(&opts.priceMode, "price-mode", "passive", "limit price mode: passive|aggressive|mixed")
	fs.IntVar(&opts.offsetBps, "price-offset-bps", 50, "limit price offset from prev close in bps")
	fs.Int64Var(&opts.seed, "seed", 1, "deterministic RNG seed")
	fs.IntVar(&opts.thinkMS, "think-ms", 0, "closed-loop think time between actions (ms)")
	fs.Float64Var(&opts.burstMult, "burst-multiplier", 0, "open-loop initial rate multiplier (0 = off)")
	fs.Float64Var(&opts.burstSeconds, "burst-seconds", 0, "open-loop burst duration in seconds")
	fs.StringVar(&opts.out, "out", "", "result JSON output path (required)")
	if err := fs.Parse(args); err != nil {
		return opts, 2
	}
	d, err := time.ParseDuration(durationRaw)
	if err != nil || d <= 0 {
		fmt.Fprintf(stderr, "invalid --duration %q\n", durationRaw)
		return opts, 2
	}
	opts.duration = d
	if opts.seedFile == "" || opts.out == "" {
		fmt.Fprintln(stderr, "--seed-file and --out are required")
		return opts, 2
	}
	if opts.concurrency < 1 {
		fmt.Fprintln(stderr, "--concurrency must be >= 1")
		return opts, 2
	}
	if opts.rate < 0 || opts.buyRatio < 0 || opts.buyRatio > 1 || opts.cancelRatio < 0 || opts.cancelRatio > 1 || opts.marketRatio < 0 || opts.marketRatio > 1 ||
		opts.readRatio < 0 || opts.readRatio > 1 {
		fmt.Fprintln(stderr, "--rate must be >= 0 and ratios within 0..1")
		return opts, 2
	}
	if opts.priceMode != "passive" && opts.priceMode != "aggressive" && opts.priceMode != "mixed" {
		fmt.Fprintln(stderr, "--price-mode must be passive, aggressive or mixed")
		return opts, 2
	}
	if opts.offsetBps < 0 || opts.offsetBps > 1000 {
		fmt.Fprintln(stderr, "--price-offset-bps must be within 0..1000")
		return opts, 2
	}
	if opts.qty <= 0 || opts.qty%100 != 0 {
		fmt.Fprintln(stderr, "--qty must be a positive multiple of 100")
		return opts, 2
	}
	if opts.accounts < 0 || opts.symbols < 0 || opts.tierIndex < 0 {
		fmt.Fprintln(stderr, "--accounts/--symbols/--tier-index must be non-negative")
		return opts, 2
	}
	if opts.thinkMS < 0 {
		fmt.Fprintln(stderr, "--think-ms must be non-negative")
		return opts, 2
	}
	return opts, 0
}

// RunLoadHTTP implements `market-bench load http`.
func RunLoadHTTP(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	opts, code := parseLoadHTTPOptions(args, stderr)
	if code != 0 {
		return code
	}
	seed, err := readSeedFile(opts.seedFile)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if len(seed.Humans) == 0 {
		fmt.Fprintln(stderr, "seed file has no human accounts")
		return 1
	}
	nAccounts := opts.accounts
	if nAccounts == 0 || nAccounts > len(seed.Humans) {
		if nAccounts > len(seed.Humans) {
			fmt.Fprintf(stderr, "--accounts %d exceeds seeded humans %d\n", nAccounts, len(seed.Humans))
			return 2
		}
		nAccounts = len(seed.Humans)
	}
	nSymbols := opts.symbols
	if nSymbols == 0 || nSymbols > len(seed.Symbols) {
		if nSymbols > len(seed.Symbols) {
			fmt.Fprintf(stderr, "--symbols %d exceeds seeded symbols %d\n", nSymbols, len(seed.Symbols))
			return 2
		}
		nSymbols = len(seed.Symbols)
	}
	if nSymbols == 0 {
		fmt.Fprintln(stderr, "seed file has no symbols")
		return 1
	}
	runID := opts.runID
	if runID == "" {
		runID = newRunID("load-http")
	}
	shortID := runID
	if len(shortID) > 12 {
		shortID = shortID[len(shortID)-12:]
	}
	baseURL := strings.TrimRight(strings.TrimSpace(opts.baseURL), "/")
	accounts := make([]*benchAccount, 0, nAccounts)
	for i := 0; i < nAccounts; i++ {
		accounts = append(accounts, &benchAccount{human: seed.Humans[i]})
	}
	buckets := make([]secCounts, int(opts.duration.Seconds())+8)
	state := &loadHTTPState{
		byStatus: map[string]int64{}, actions: map[string]int64{},
		rejectCodes: map[string]int64{}, errStatus: map[string]int64{},
		buckets: buckets, start: time.Now(),
	}
	runner := &loadHTTPRunner{
		opts:     opts,
		seed:     seed,
		accounts: accounts,
		symbols:  seed.Symbols[:nSymbols],
		state:    state,
		shortID:  shortID,
		client: &http.Client{
			Timeout: 30 * time.Second,
			Transport: &http.Transport{
				MaxIdleConns:        256,
				MaxIdleConnsPerHost: opts.concurrency + 4,
				IdleConnTimeout:     90 * time.Second,
				DisableCompression:  true,
			},
		},
	}
	runner.opts.baseURL = baseURL
	started := time.Now().UTC()
	runner.run(ctx, stderr)
	ended := time.Now().UTC()

	meta := newRunMeta("load-http", runID, opts.scenario, opts.tier, opts.tierIndex)
	meta.StartedAt = formatTime(started)
	meta.EndedAt = formatTime(ended)
	meta.DurationSeconds = roundTo(ended.Sub(started).Seconds(), 3)
	meta.Config = map[string]any{
		"concurrency": opts.concurrency, "rate": opts.rate, "duration_seconds": opts.duration.Seconds(),
		"accounts": nAccounts, "symbols": nSymbols, "qty": opts.qty,
		"buy_ratio": opts.buyRatio, "cancel_ratio": opts.cancelRatio, "market_ratio": opts.marketRatio, "read_ratio": opts.readRatio,
		"price_mode": opts.priceMode, "price_offset_bps": opts.offsetBps, "seed": opts.seed,
		"think_ms": opts.thinkMS, "burst_multiplier": opts.burstMult, "burst_seconds": opts.burstSeconds,
	}

	state.mu.Lock()
	total := state.total
	errs := state.errors
	businessRejects := state.businessRejects
	actions := copyInt64Map(state.actions)
	rejectCodes := copyInt64Map(state.rejectCodes)
	errStatus := copyInt64Map(state.errStatus)
	byStatus := copyInt64Map(state.byStatus)
	submitSamples := state.submitSamples
	cancelSamples := state.cancelSamples
	readSamples := state.readSamples
	bucketCopy := append([]secCounts(nil), state.buckets...)
	state.mu.Unlock()

	errRate := 0.0
	if total > 0 {
		errRate = float64(errs) / float64(total)
	}
	perSecond := make([]HTTPSecBucket, 0, len(bucketCopy))
	for i, b := range bucketCopy {
		if b.submit == 0 && b.cancel == 0 && b.read == 0 && b.errors == 0 && b.businessRejects == 0 {
			continue
		}
		perSecond = append(perSecond, HTTPSecBucket{
			Second: i, Submit: b.submit, Cancel: b.cancel, Read: b.read,
			Errors: b.errors, BusinessRejects: b.businessRejects,
		})
	}
	result := HTTPResult{
		RunMeta: meta,
		Requests: HTTPRequests{
			Total: total, ByStatus: byStatus, Errors: errs, ErrorRate: roundTo(errRate, 6),
			BusinessRejects: businessRejects, Submit: actions["submit"], Cancel: actions["cancel"], Read: actions["read"],
		},
		LatencyMS: HTTPLatency{
			Submit: summarizeSamples(submitSamples),
			Cancel: summarizeSamples(cancelSamples),
			Read:   summarizeSamples(readSamples),
		},
		ActionCounts:    actions,
		BusinessRejects: rejectCodes,
		ErrorsByStatus:  errStatus,
		PerSecond:       perSecond,
	}
	if err := writeJSONFile(opts.out, result); err != nil {
		fmt.Fprintf(stderr, "write result: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "load http run_id=%s total=%d errors=%d business_rejects=%d out=%s\n",
		runID, total, errs, businessRejects, opts.out)
	return 0
}

func copyInt64Map(in map[string]int64) map[string]int64 {
	out := make(map[string]int64, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func (r *loadHTTPRunner) run(ctx context.Context, stderr io.Writer) {
	start := time.Now()
	deadline := start.Add(r.opts.duration)
	if r.opts.rate > 0 {
		jobs := make(chan struct{}, r.opts.concurrency*4)
		var wg sync.WaitGroup
		for i := 0; i < r.opts.concurrency; i++ {
			wg.Add(1)
			go func(worker int) {
				defer wg.Done()
				rng := rand.New(rand.NewSource(r.opts.seed + int64(worker)*7919))
				for range jobs {
					if ctx.Err() != nil {
						return
					}
					r.runOne(ctx, rng)
				}
			}(i)
		}
		next := start
	dispatch:
		for {
			if ctx.Err() != nil || !next.Before(deadline) {
				break
			}
			if wait := time.Until(next); wait > 0 {
				timer := time.NewTimer(wait)
				select {
				case <-ctx.Done():
					timer.Stop()
					break dispatch
				case <-timer.C:
				}
			}
			select {
			case jobs <- struct{}{}:
			case <-ctx.Done():
				break dispatch
			}
			elapsed := time.Since(start).Seconds()
			eff := r.opts.rate
			if r.opts.burstMult > 0 && r.opts.burstSeconds > 0 && elapsed < r.opts.burstSeconds {
				eff = r.opts.rate * r.opts.burstMult
			}
			if eff <= 0 {
				break
			}
			next = next.Add(time.Duration(float64(time.Second) / eff))
		}
		close(jobs)
		wg.Wait()
		return
	}
	var wg sync.WaitGroup
	for i := 0; i < r.opts.concurrency; i++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			rng := rand.New(rand.NewSource(r.opts.seed + int64(worker)*7919))
			for {
				if ctx.Err() != nil || !time.Now().Before(deadline) {
					return
				}
				r.runOne(ctx, rng)
				if r.opts.thinkMS > 0 {
					if sleep := time.Duration(r.opts.thinkMS) * time.Millisecond; time.Now().Add(sleep).Before(deadline) {
						time.Sleep(sleep)
					}
				}
			}
		}(i)
	}
	wg.Wait()
}

func (r *loadHTTPRunner) nextAccount() *benchAccount {
	n := r.acctSeq.Add(1) - 1
	return r.accounts[int(n%uint64(len(r.accounts)))]
}

func (r *loadHTTPRunner) doReq(ctx context.Context, method, fullURL, token string, body []byte, idem string) (int, []byte, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, rd)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if idem != "" {
		req.Header.Set("Idempotency-Key", idem)
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, data, nil
}

func (r *loadHTTPRunner) runOne(ctx context.Context, rng *rand.Rand) {
	acct := r.nextAccount()
	sym := r.symbols[rng.Intn(len(r.symbols))]
	if r.opts.readRatio > 0 && rng.Float64() < r.opts.readRatio {
		r.doRead(ctx, acct, sym)
		return
	}
	if r.opts.cancelRatio > 0 && rng.Float64() < r.opts.cancelRatio {
		if orderID, ok := acct.takeOrder(rng); ok {
			r.doCancel(ctx, acct, orderID)
			return
		}
	}
	r.doSubmit(ctx, acct, sym, rng)
}

func (r *loadHTTPRunner) doRead(ctx context.Context, acct *benchAccount, sym SeedSymbol) {
	seq := r.seq.Add(1)
	var fullURL string
	if seq%2 == 0 {
		fullURL = fmt.Sprintf("%s/api/v1/market/%s/symbols/%s/orderbook", r.opts.baseURL, r.seed.MarketID, url.PathEscape(sym.Symbol))
	} else {
		fullURL = fmt.Sprintf("%s/api/v1/market/%s/me/orders?limit=20", r.opts.baseURL, r.seed.MarketID)
	}
	t0 := time.Now()
	status, _, err := r.doReq(ctx, http.MethodGet, fullURL, acct.human.Token, nil, "")
	dur := float64(time.Since(t0)) / float64(time.Millisecond)
	switch {
	case err != nil:
		r.state.record("read", dur, 0, "error", "")
	case status == http.StatusOK:
		r.state.record("read", dur, status, "ok", "")
	default:
		r.state.record("read", dur, status, "error", "")
	}
}

func (r *loadHTTPRunner) doCancel(ctx context.Context, acct *benchAccount, orderID string) {
	seq := r.seq.Add(1)
	idem := fmt.Sprintf("bench-cxl-%s-%d", r.shortID, seq)
	fullURL := fmt.Sprintf("%s/api/v1/market/orders/%s/cancel", r.opts.baseURL, url.PathEscape(orderID))
	t0 := time.Now()
	status, body, err := r.doReq(ctx, http.MethodPost, fullURL, acct.human.Token, nil, idem)
	dur := float64(time.Since(t0)) / float64(time.Millisecond)
	if err != nil {
		r.state.record("cancel", dur, 0, "error", "")
		return
	}
	if status == http.StatusOK {
		r.state.record("cancel", dur, status, "ok", "")
		return
	}
	code := parseErrorCode(body)
	switch code {
	case "ORDER_NOT_CANCELABLE", "ORDER_NOT_FOUND":
		r.state.record("cancel", dur, status, "business_reject", code)
	default:
		r.state.record("cancel", dur, status, "error", "")
	}
}

func (r *loadHTTPRunner) doSubmit(ctx context.Context, acct *benchAccount, sym SeedSymbol, rng *rand.Rand) {
	seq := r.seq.Add(1)
	side := "buy"
	if rng.Float64() >= r.opts.buyRatio {
		side = "sell"
	}
	orderType, tif := "limit", "day"
	if r.opts.marketRatio > 0 && rng.Float64() < r.opts.marketRatio {
		orderType, tif = "market", "ioc"
	}
	req := submitOrderReq{
		ClientOrderID: fmt.Sprintf("bench-%s-%d", r.shortID, seq),
		Symbol:        sym.Symbol, Side: side, OrderType: orderType, TIF: tif, Qty: r.opts.qty,
	}
	if orderType == "limit" {
		p := limitBenchPrice(sym, side, r.opts.priceMode, r.opts.offsetBps, rng)
		req.Price = &p
	}
	payload, _ := json.Marshal(req)
	fullURL := fmt.Sprintf("%s/api/v1/market/%s/orders", r.opts.baseURL, r.seed.MarketID)
	t0 := time.Now()
	status, body, err := r.doReq(ctx, http.MethodPost, fullURL, acct.human.Token, payload, "")
	dur := float64(time.Since(t0)) / float64(time.Millisecond)
	if err != nil {
		r.state.record("submit", dur, 0, "error", "")
		return
	}
	if status == http.StatusOK || status == http.StatusCreated {
		var resp submitOrderResp
		if err := json.Unmarshal(body, &resp); err != nil {
			r.state.record("submit", dur, status, "error", "")
			return
		}
		if resp.Status == "REJECTED" || resp.RejectCode != "" {
			code := resp.RejectCode
			if code == "" {
				code = "REJECTED"
			}
			r.state.record("submit", dur, status, "business_reject", code)
			return
		}
		if resp.OrderID != "" && orderType == "limit" && tif == "day" {
			acct.addOrder(resp.OrderID)
		}
		r.state.record("submit", dur, status, "ok", "")
		return
	}
	r.state.record("submit", dur, status, "error", "")
}

func parseErrorCode(body []byte) string {
	var e apiErrorResp
	if err := json.Unmarshal(body, &e); err == nil && e.Error.Code != "" {
		return e.Error.Code
	}
	return ""
}

// limitBenchPrice derives a limit price from prev close with an offset in bps:
// passive buys sit below prev close and sells above; aggressive is the
// reverse; mixed picks per order. Result is clamped into the symbol band.
func limitBenchPrice(sym SeedSymbol, side, mode string, offsetBps int, rng *rand.Rand) int64 {
	aggressive := false
	switch mode {
	case "aggressive":
		aggressive = true
	case "mixed":
		aggressive = rng.Intn(2) == 0
	}
	buy := side == "buy"
	up := (buy && aggressive) || (!buy && !aggressive)
	factor := int64(10000)
	if up {
		factor += int64(offsetBps)
	} else {
		factor -= int64(offsetBps)
	}
	price := (sym.PrevClose*factor + 5000) / 10000
	if price < sym.LimitDown {
		price = sym.LimitDown
	}
	if price > sym.LimitUp {
		price = sym.LimitUp
	}
	if price <= 0 {
		price = sym.PrevClose
	}
	return price
}
