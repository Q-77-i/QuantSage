package bench

import (
	"bytes"
	"context"
	"encoding/json"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestSummarizeSamplesAndPercentile(t *testing.T) {
	if got := summarizeSamples(nil); got != nil {
		t.Fatalf("empty samples = %+v, want nil", got)
	}
	samples := []float64{5, 1, 4, 2, 3, 100}
	got := summarizeSamples(samples)
	if got == nil || got.Count != 6 {
		t.Fatalf("stats = %+v", got)
	}
	if got.P50 != 4 {
		// nearest-rank on 6 values lands on index round(5*0.5)=3 -> 4
		t.Fatalf("P50 = %v, want 4", got.P50)
	}
	if got.P99 != 100 || got.Min != 1 || got.Max != 100 {
		t.Fatalf("stats = %+v", got)
	}
}

func TestSignSessionTokenShape(t *testing.T) {
	secret := []byte("0123456789abcdef0123456789abcdef")
	now := time.Unix(1700000000, 0).UTC()
	tok, err := signSessionToken(secret, 42, 3, now, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		t.Fatalf("token parts = %d", len(parts))
	}
	payload, err := decodeBase64URL(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var claims map[string]any
	if err := json.Unmarshal(payload, &claims); err != nil {
		t.Fatal(err)
	}
	if claims["sub"] != "42" || claims["ver"] != float64(3) || claims["iat"] != float64(1700000000) || claims["rem"] != true {
		t.Fatalf("claims = %+v", claims)
	}
	if _, err := signSessionToken(nil, 1, 0, now, time.Hour); err == nil {
		t.Fatal("empty secret must fail")
	}
}

func decodeBase64URL(s string) ([]byte, error) {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	var out []byte
	var buf uint32
	bits := 0
	for _, c := range s {
		idx := strings.IndexRune(alphabet, c)
		if idx < 0 {
			return nil, os.ErrInvalid
		}
		buf = buf<<6 | uint32(idx)
		bits += 6
		if bits >= 8 {
			bits -= 8
			out = append(out, byte(buf>>bits))
		}
	}
	return out, nil
}

func TestSeedAITargetsDistribution(t *testing.T) {
	if got := seedAITargets(0); len(got) != 0 {
		t.Fatalf("total 0 = %+v", got)
	}
	if got := seedAITargets(1); len(got) != 1 || got[0].Count != 1 {
		t.Fatalf("total 1 = %+v", got)
	}
	got := seedAITargets(11)
	sum := 0
	for _, tgt := range got {
		if tgt.Count != 1 {
			t.Fatalf("total 11 = %+v", got)
		}
		sum++
	}
	if sum != 11 {
		t.Fatalf("total 11 combos = %d", sum)
	}
	got = seedAITargets(12)
	if got[0].Count != 2 || got[1].Count != 1 {
		t.Fatalf("total 12 = %+v", got)
	}
	got = seedAITargets(800)
	total := 0
	for _, tgt := range got {
		total += tgt.Count
		if tgt.Count < 70 || tgt.Count > 73 {
			t.Fatalf("total 800 has unexpected count %d: %+v", tgt.Count, got)
		}
	}
	if total != 800 {
		t.Fatalf("total 800 sum = %d", total)
	}
}

func TestSeedOptionsValidation(t *testing.T) {
	base := func() *seedOptions {
		return &seedOptions{adminDSN: "postgres://x", outDir: "/tmp/x", symbols: 1, humans: 1, shards: 1, jwtSecret: "0123456789abcdef0123456789abcdef"}
	}
	if err := validateSeedOptions(base()); err != nil {
		t.Fatalf("valid options: %v", err)
	}
	ok := base()
	ok.seedShares = 100
	if err := validateSeedOptions(ok); err != nil {
		t.Fatalf("valid seed-shares: %v", err)
	}
	for _, bad := range []int64{-100, 150} {
		o := base()
		o.seedShares = bad
		if err := validateSeedOptions(o); err == nil {
			t.Fatalf("seed-shares %d should be rejected", bad)
		}
	}
}

func TestLimitBenchPrice(t *testing.T) {
	sym := SeedSymbol{PrevClose: 1000, LimitUp: 1100, LimitDown: 900}
	rng := rand.New(rand.NewSource(1))
	if p := limitBenchPrice(sym, "buy", "passive", 50, rng); p >= 1000 || p < 990 {
		t.Fatalf("passive buy price = %d", p)
	}
	if p := limitBenchPrice(sym, "sell", "passive", 50, rng); p <= 1000 || p > 1010 {
		t.Fatalf("passive sell price = %d", p)
	}
	if p := limitBenchPrice(sym, "buy", "aggressive", 50, rng); p <= 1000 {
		t.Fatalf("aggressive buy price = %d", p)
	}
	if p := limitBenchPrice(sym, "sell", "aggressive", 50, rng); p >= 1000 {
		t.Fatalf("aggressive sell price = %d", p)
	}
	if p := limitBenchPrice(sym, "buy", "aggressive", 5000, rng); p != 1100 {
		t.Fatalf("clamped buy price = %d, want limit up 1100", p)
	}
	if p := limitBenchPrice(sym, "sell", "aggressive", 5000, rng); p != 900 {
		t.Fatalf("clamped sell price = %d, want limit down 900", p)
	}
}

func TestComputeCapacity(t *testing.T) {
	nilCap := computeCapacity(nil)
	if nilCap.NAIMax != nil || len(nilCap.Notes) == 0 {
		t.Fatalf("nil inputs = %+v", nilCap)
	}
	f := func(v float64) *float64 { return &v }
	in := &CapacityInputs{
		Alpha: f(0.6), COrderOrdersPerSec: f(100), HumanPeakOrderRate: f(10),
		AIDecisionHz: f(1), POrderPlusPCancel: f(1),
		CSettleTradesPerSec: f(200), HumanFillRatePerSec: f(20), AIFillRatePerAI: f(0.5),
	}
	got := computeCapacity(in)
	if got.NAIMaxOrder == nil || *got.NAIMaxOrder != 50 {
		t.Fatalf("n_ai_max_order = %v", got.NAIMaxOrder)
	}
	if got.NAIMaxSettle == nil || *got.NAIMaxSettle != 200 {
		t.Fatalf("n_ai_max_settle = %v", got.NAIMaxSettle)
	}
	if got.NAIMax == nil || *got.NAIMax != 50 {
		t.Fatalf("n_ai_max = %v", got.NAIMax)
	}
	clamped := computeCapacity(&CapacityInputs{Alpha: f(0.6), COrderOrdersPerSec: f(5), HumanPeakOrderRate: f(10), AIDecisionHz: f(1), POrderPlusPCancel: f(1)})
	if clamped.NAIMaxOrder == nil || *clamped.NAIMaxOrder != 0 {
		t.Fatalf("clamped order = %v", clamped.NAIMaxOrder)
	}
	missing := computeCapacity(&CapacityInputs{Alpha: f(0.6)})
	if missing.NAIMax != nil || len(missing.Notes) < 2 {
		t.Fatalf("missing inputs = %+v", missing)
	}
}

func TestMicroModes(t *testing.T) {
	for _, mode := range []string{"continuous", "rest", "auction", "snapshot"} {
		mode := mode
		t.Run(mode, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "micro.json")
			var stdout, stderr bytes.Buffer
			code := RunMicro(context.Background(), []string{
				"--mode", mode, "--orders", "300", "--depth", "5", "--symbols", "1", "--out", out,
			}, &stdout, &stderr)
			if code != 0 {
				t.Fatalf("RunMicro code=%d stderr=%s", code, stderr.String())
			}
			raw, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			var res MicroResult
			if err := json.Unmarshal(raw, &res); err != nil {
				t.Fatal(err)
			}
			if res.SchemaVersion != 1 || res.Mode != mode || res.Orders != 300 {
				t.Fatalf("meta = %+v", res.RunMeta)
			}
			if res.SnapshotBytes <= 0 || res.P99NS < res.P50NS {
				t.Fatalf("stats = %+v", res)
			}
			if mode == "continuous" || mode == "auction" {
				if res.Trades <= 0 {
					t.Fatalf("expected trades, got %+v", res)
				}
			}
			if mode == "auction" && res.UncrossMS == nil {
				t.Fatalf("auction missing uncross_ms")
			}
		})
	}
}

func TestReplayMemoryMode(t *testing.T) {
	out := filepath.Join(t.TempDir(), "replay.json")
	var stdout, stderr bytes.Buffer
	code := RunReplay(context.Background(), []string{
		"--mode", "memory", "--commands", "300", "--snapshot-tail", "20", "--out", out,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("RunReplay code=%d stderr=%s", code, stderr.String())
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var res ReplayResult
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatal(err)
	}
	if !res.StateHashMatch || res.RestoreMS == nil || res.ReplayMS == nil || res.USPerEntry == nil || res.LoadEngineMS != nil {
		t.Fatalf("replay result = %+v", res)
	}
	if res.SnapshotSeq != 280 || res.TailEntries != 20 || res.Commands != 300 {
		t.Fatalf("replay counts = %+v", res)
	}
}

func TestLoadHTTPAgainstMockServer(t *testing.T) {
	var orderSeq atomic.Int64
	var nonBuy atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/v1/market/") && strings.HasSuffix(r.URL.Path, "/orders"):
			var body struct {
				Side string `json:"side"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Side != "buy" {
				nonBuy.Add(1)
			}
			n := orderSeq.Add(1)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"order_id": "ord-" + time.Now().Format("150405") + "-" + strconv.FormatInt(n, 10), "status": "QUEUED"})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/cancel"):
			if r.Header.Get("Idempotency-Key") == "" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"order_id":"x","status":"CANCELLED"}`))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/orderbook"):
			_, _ = w.Write([]byte(`{"bids":[],"asks":[]}`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/me/orders"):
			_, _ = w.Write([]byte(`{"items":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	seedPath := filepath.Join(dir, "seed.json")
	seed := SeedFile{
		SchemaVersion: 1, MarketID: "mkt-1",
		Symbols: []SeedSymbol{{Symbol: "600001", PrevClose: 1000, LimitUp: 1100, LimitDown: 900}},
		Humans:  []SeedHuman{{UserID: 1, AccountID: "acct-1", Token: "tok"}},
	}
	if err := writeJSONFile(seedPath, seed); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "load.json")
	var stdout, stderr bytes.Buffer
	code := RunLoadHTTP(context.Background(), []string{
		"--seed-file", seedPath, "--base-url", srv.URL, "--concurrency", "2", "--duration", "250ms",
		"--cancel-ratio", "0.3", "--read-ratio", "0.2", "--price-mode", "mixed", "--buy-ratio", "1",
		"--scenario", "smoke", "--tier", "t1", "--tier-index", "1", "--out", out,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("RunLoadHTTP code=%d stderr=%s", code, stderr.String())
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var res HTTPResult
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatal(err)
	}
	if res.Subcommand != "load-http" || res.Scenario != "smoke" || res.Tier != "t1" || res.TierIndex != 1 {
		t.Fatalf("meta = %+v", res.RunMeta)
	}
	if res.Requests.Total == 0 || res.Requests.Submit == 0 {
		t.Fatalf("requests = %+v", res.Requests)
	}
	if res.Requests.Errors != 0 || res.Requests.ErrorRate != 0 {
		t.Fatalf("unexpected errors: %+v", res.Requests)
	}
	if res.Requests.Total != res.Requests.Submit+res.Requests.Cancel+res.Requests.Read {
		t.Fatalf("action count mismatch: %+v", res.Requests)
	}
	if res.LatencyMS.Submit == nil || res.LatencyMS.Submit.Count == 0 {
		t.Fatalf("missing submit latency: %+v", res.LatencyMS)
	}
	if len(res.PerSecond) == 0 {
		t.Fatalf("missing per_second timeline")
	}
	if nonBuy.Load() != 0 {
		t.Fatalf("--buy-ratio 1 produced %d sell submits", nonBuy.Load())
	}
}

func TestSummarizeEvaluation(t *testing.T) {
	dir := t.TempDir()
	runsDir := filepath.Join(dir, "runs")
	now := time.Now().UTC()
	ts, _ := time.Parse("2006-01-02T15:04:05.000Z", now.Format("2006-01-02T15:04:05.000Z"))
	mkHTTP := func(runID, tier string, idx int, submitP99 float64) HTTPResult {
		meta := newRunMeta("load-http", runID, "standalone", tier, idx)
		meta.StartedAt = formatTime(ts)
		meta.EndedAt = formatTime(ts.Add(10 * time.Second))
		meta.DurationSeconds = 10
		return HTTPResult{
			RunMeta:  meta,
			Requests: HTTPRequests{Total: 100, Submit: 100, ByStatus: map[string]int64{"201": 100}},
			LatencyMS: HTTPLatency{
				Submit: &LatencyStats{P50: submitP99 / 2, P95: submitP99 * 0.9, P99: submitP99, Max: submitP99, Count: 100},
			},
			ActionCounts: map[string]int64{"submit": 100},
		}
	}
	mkWS := func(runID, tier string, idx int, p99 float64) WSResult {
		meta := newRunMeta("load-ws", runID, "standalone", tier, idx)
		meta.StartedAt = formatTime(ts)
		meta.EndedAt = formatTime(ts.Add(10 * time.Second))
		meta.DurationSeconds = 10
		return WSResult{
			RunMeta:  meta,
			Conns:    WSConns{Requested: 4, Connected: 4},
			Messages: WSMessages{Delta: 50},
			FanoutMS: &LatencyStats{P50: p99 / 2, P95: p99 * 0.9, P99: p99, Max: p99, Count: 50},
		}
	}
	if err := writeJSONFile(filepath.Join(runsDir, "http-t1.json"), mkHTTP("http-t1", "t1", 1, 50)); err != nil {
		t.Fatal(err)
	}
	if err := writeJSONFile(filepath.Join(runsDir, "ws-t1.json"), mkWS("ws-t1", "t1", 1, 100)); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := RunSummarize(context.Background(), []string{"--results-dir", dir}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("summarize code=%d stderr=%s", code, stderr.String())
	}
	raw, err := os.ReadFile(filepath.Join(dir, "summary.json"))
	if err != nil {
		t.Fatal(err)
	}
	var sum Summary
	if err := json.Unmarshal(raw, &sum); err != nil {
		t.Fatal(err)
	}
	if len(sum.Runs) != 1 || sum.Runs[0].Overall != "pass" {
		t.Fatalf("runs = %+v", sum.Runs)
	}
	if sum.Runs[0].SLO["intake_p99_ms"].Status != "pass" || sum.Runs[0].SLO["ws_fanout_p99_ms"].Status != "pass" {
		t.Fatalf("slo = %+v", sum.Runs[0].SLO)
	}
	if sum.Scenarios["standalone"].SaturationStatus != "none_observed" {
		t.Fatalf("scenario = %+v", sum.Scenarios["standalone"])
	}
	// Add a failing tier t2 and verify saturation / safe tier detection.
	if err := writeJSONFile(filepath.Join(runsDir, "http-t2.json"), mkHTTP("http-t2", "t2", 2, 500)); err != nil {
		t.Fatal(err)
	}
	stderr.Reset()
	code = RunSummarize(context.Background(), []string{"--results-dir", dir}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("summarize2 code=%d stderr=%s", code, stderr.String())
	}
	raw, _ = os.ReadFile(filepath.Join(dir, "summary.json"))
	if err := json.Unmarshal(raw, &sum); err != nil {
		t.Fatal(err)
	}
	sc := sum.Scenarios["standalone"]
	if sc.SaturationStatus != "observed" || sc.SaturationTier != "t2" || sc.SafeTier != "t1" {
		t.Fatalf("scenario = %+v", sc)
	}
	md, err := os.ReadFile(filepath.Join(dir, "summary.md"))
	if err != nil || !strings.Contains(string(md), "intake_p99_ms") {
		t.Fatalf("summary.md missing: %v", err)
	}
}
