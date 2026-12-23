package marketpg

import (
	"context"
	"strings"
	"sync"
	"testing"

	"quantsage/market/internal/domain"
)

type fakeStrategyClient struct {
	mu       sync.Mutex
	calls    []StrategyDecisionRequest
	decideFn func(req StrategyDecisionRequest) (StrategyDecisionResponse, error)
}

func (f *fakeStrategyClient) Decide(ctx context.Context, req StrategyDecisionRequest) (StrategyDecisionResponse, error) {
	f.mu.Lock()
	f.calls = append(f.calls, req)
	fn := f.decideFn
	f.mu.Unlock()
	if fn == nil {
		return StrategyDecisionResponse{OK: true, Signals: []StrategySignal{}}, nil
	}
	return fn(req)
}

func (f *fakeStrategyClient) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeStrategyClient) lastCall() StrategyDecisionRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		return StrategyDecisionRequest{}
	}
	return f.calls[len(f.calls)-1]
}

type strategyFixture struct {
	StrategyID string
	BacktestID string
}

func ensureStrategyPublicTables(t *testing.T, svc *Service) {
	t.Helper()
	ctx := context.Background()
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS public.strategies (
			id UUID PRIMARY KEY, user_id BIGINT NOT NULL, name TEXT NOT NULL, code TEXT NOT NULL,
			params JSONB NOT NULL DEFAULT '{}'::jsonb, version INT NOT NULL DEFAULT 1,
			created_at TIMESTAMPTZ NOT NULL DEFAULT now(), updated_at TIMESTAMPTZ NOT NULL DEFAULT now())`,
		`CREATE TABLE IF NOT EXISTS public.strategy_versions (
			id UUID PRIMARY KEY, strategy_id UUID NOT NULL, version_no INT NOT NULL,
			name TEXT NOT NULL, code TEXT NOT NULL, params JSONB NOT NULL DEFAULT '{}'::jsonb,
			created_at TIMESTAMPTZ NOT NULL DEFAULT now())`,
		`CREATE TABLE IF NOT EXISTS public.backtest_runs (
			id UUID PRIMARY KEY, user_id BIGINT NOT NULL, created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
			request JSONB NOT NULL, report JSONB NOT NULL, strategy_id UUID, strategy_version INT, task_id UUID)`,
		`CREATE TABLE IF NOT EXISTS public.tasks (
			id UUID PRIMARY KEY, user_id BIGINT, kind TEXT, status TEXT,
			request JSONB NOT NULL DEFAULT '{}'::jsonb, progress JSONB NOT NULL DEFAULT '{}'::jsonb)`,
	}
	for _, stmt := range stmts {
		if _, err := svc.Pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("create public table: %v", err)
		}
	}
}

func insertStrategyFixture(t *testing.T, svc *Service, userID int64, symbol, versionParams string) strategyFixture {
	t.Helper()
	ctx := context.Background()
	strategyID := NewUUID()
	backtestID := NewUUID()
	if _, err := svc.Pool.Exec(ctx, `
		INSERT INTO public.strategies (id, user_id, name, code, version)
		VALUES ($1, $2, '测试策略', 'def on_bar(ctx): return []', 1)`, uuidParam(strategyID), userID); err != nil {
		t.Fatalf("insert strategy: %v", err)
	}
	if _, err := svc.Pool.Exec(ctx, `
		INSERT INTO public.strategy_versions (id, strategy_id, version_no, name, code, params)
		VALUES ($1, $2, 1, '测试策略', 'def on_bar(ctx): return []', $3::jsonb)`,
		uuidParam(NewUUID()), uuidParam(strategyID), versionParams); err != nil {
		t.Fatalf("insert strategy version: %v", err)
	}
	if _, err := svc.Pool.Exec(ctx, `
		INSERT INTO public.backtest_runs (id, user_id, request, report, strategy_id, strategy_version)
		VALUES ($1, $2, $3::jsonb, '{"metrics":{},"equity_curve":[]}'::jsonb, $4, 1)`,
		uuidParam(backtestID), userID, `{"symbol":"`+symbol+`"}`, uuidParam(strategyID)); err != nil {
		t.Fatalf("insert backtest run: %v", err)
	}
	return strategyFixture{StrategyID: strategyID, BacktestID: backtestID}
}

func TestStrategyRunnerDecisionMappingIdempotencyAndNextDay(t *testing.T) {
	ctx := context.Background()
	pool := newTestDB(t)
	svc := NewService(pool)
	mkt, err := svc.CreateSeason(ctx, CreateSeasonRequest{
		Name: "S2d runner", SeasonNo: 1, StartDate: "2026-12-24", EndDate: "2026-12-25",
		TradingDays: []string{"2026-12-24", "2026-12-25"},
		Symbols:     []SeasonSymbolRequest{{Symbol: "600519", ShardID: 0, PrevCloseCents: 1000, IssuedShares: 1_000_000, FloatShares: 1_000_000}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.OpenMarket(ctx, mkt.ID, "continuous", 1, "open"); err != nil {
		t.Fatal(err)
	}
	ensureStrategyPublicTables(t, svc)
	userID := insertTestUser(t, ctx, svc, "s2d-strategy@example.com")
	if _, _, err := svc.JoinSeason(ctx, mkt.ID, userID, "join-strategy"); err != nil {
		t.Fatal(err)
	}
	fx := insertStrategyFixture(t, svc, userID, "600519", `{"fast":5,"slow":20}`)
	binding, err := svc.BindStrategy(ctx, BindStrategyRequest{
		MarketID: mkt.ID, StrategyID: fx.StrategyID, StrategyVersion: 1, BacktestRunID: fx.BacktestID,
		DecisionTime: "pre_open", Params: map[string]any{"fast": 7}, ActorUserID: userID, RequestID: "bind-strategy",
	})
	if err != nil {
		t.Fatalf("BindStrategy: %v", err)
	}
	host := startHost(t, svc, mkt.ID, "leader-strategy", 5)
	settler := NewSettler(pool)
	drainPipeline(t, ctx, host, settler)
	drainFunc := func(c context.Context, _ string) error {
		for {
			n, err := host.ProcessAll(c, 0)
			if err != nil {
				return err
			}
			s, err := settler.ProcessAll(c)
			if err != nil {
				return err
			}
			if n == 0 && s == 0 {
				return nil
			}
		}
	}
	client := &fakeStrategyClient{}
	client.decideFn = func(req StrategyDecisionRequest) (StrategyDecisionResponse, error) {
		return StrategyDecisionResponse{OK: true, Signals: []StrategySignal{{Side: "buy", Reason: "golden cross"}}}, nil
	}
	runner := NewStrategyRunner(pool, client)
	res, err := runner.RunMarket(ctx, mkt.ID)
	if err != nil {
		t.Fatalf("RunMarket day1: %v", err)
	}
	if res.Skipped || res.Bindings != 1 || res.Ran != 1 || res.Placed != 1 || res.Failed != 0 || res.Rejected != 0 {
		t.Fatalf("day1 result = %+v", res)
	}
	if client.callCount() != 1 {
		t.Fatalf("decision calls = %d want 1", client.callCount())
	}
	req := client.lastCall()
	if req.Symbol != "600519" || req.DecisionDate != "2026-12-24" || req.AnchorDate != "2026-12-24" ||
		req.AnchorPrevCloseCents != 1000 || len(req.MarketBars) != 0 {
		t.Fatalf("day1 request market data = %+v", req)
	}
	if req.Params["fast"] != float64(7) || req.Params["slow"] != float64(20) {
		t.Fatalf("merged params = %+v", req.Params)
	}
	if req.Account.CashAvailableCents != 100_000_000 || req.Account.EquityCents != 100_000_000 ||
		req.Account.PositionShares != 0 || req.LookbackBars != 250 {
		t.Fatalf("day1 account snapshot = %+v", req.Account)
	}
	if req.StrategyID != fx.StrategyID || req.BacktestRunID != fx.BacktestID || req.StrategyVersion != 1 ||
		req.Source == "" || req.StrategyName != "测试策略" {
		t.Fatalf("day1 request identity = %+v", req)
	}
	// Order: BUY -> limit IOC at limit-up, qty sized by equity/N budget & buy reservation.
	var orderID, origin, side, orderType, tif, strategyID, strategyVersion, backtestRunID string
	var price, qty int64
	if err := pool.QueryRow(ctx, `
		SELECT o.id::text, origin, side, order_type, tif, COALESCE(price,0), qty,
		       strategy_id::text, strategy_version::text, backtest_run_id::text
		FROM market.orders o WHERE o.market_id=$1 AND o.account_id=(SELECT id FROM market.accounts WHERE market_id=$1 AND user_id=$2)`,
		uuidParam(mkt.ID), userID).Scan(&orderID, &origin, &side, &orderType, &tif, &price, &qty,
		&strategyID, &strategyVersion, &backtestRunID); err != nil {
		t.Fatal(err)
	}
	if origin != "strategy" || side != "buy" || orderType != "limit" || tif != "ioc" || price != 1100 || qty != 90_800 {
		t.Fatalf("strategy order = origin=%s side=%s type=%s tif=%s price=%d qty=%d", origin, side, orderType, tif, price, qty)
	}
	if strategyID != fx.StrategyID || strategyVersion != "1" || backtestRunID != fx.BacktestID {
		t.Fatalf("strategy order refs = %s/%s/%s", strategyID, strategyVersion, backtestRunID)
	}
	var runStatus, runSymbol, sigJSON, orderIDsJSON string
	var signalCount, orderCount, rejectedCount int
	if err := pool.QueryRow(ctx, `
		SELECT status, symbol, signal_count, order_count, rejected_count, signals::text, order_ids::text
		FROM market.strategy_runs WHERE binding_id=$1 AND trade_date='2026-12-24'`,
		binding.BindingID).Scan(&runStatus, &runSymbol, &signalCount, &orderCount, &rejectedCount, &sigJSON, &orderIDsJSON); err != nil {
		t.Fatal(err)
	}
	if runStatus != "done" || runSymbol != "600519" || signalCount != 1 || orderCount != 1 || rejectedCount != 0 ||
		!strings.Contains(sigJSON, `"status": "placed"`) || !strings.Contains(orderIDsJSON, orderID) {
		t.Fatalf("strategy_run = %s/%s counts=%d/%d/%d signals=%s orders=%s", runStatus, runSymbol, signalCount, orderCount, rejectedCount, sigJSON, orderIDsJSON)
	}
	// Second call same day is a no-op (no second decision / order).
	res, err = runner.RunMarket(ctx, mkt.ID)
	if err != nil || res.Ran != 0 || res.Placed != 0 || client.callCount() != 1 {
		t.Fatalf("day1 replay = %+v calls=%d err=%v", res, client.callCount(), err)
	}
	drainPipeline(t, ctx, host, settler)
	o, _ := svc.GetOrder(ctx, orderID)
	if o.Status != domain.StatusCancelled {
		t.Fatalf("IOC buy without counterparty = %+v", o)
	}
	assertReconciles(t, ctx, svc, mkt.ID)

	// Day 2: close day1, advance (pre_open skipped), phase continuous -> SELL mapping.
	closed, err := svc.CloseMarketDay(ctx, mkt.ID, 0, "close-day1", drainFunc)
	if err != nil || closed.Reconciliation == nil || !closed.Reconciliation.Passed {
		t.Fatalf("close day1 = %+v err=%v", closed, err)
	}
	if _, err := svc.AdvanceTradingDay(ctx, mkt.ID, 1, "advance-day2"); err != nil {
		t.Fatalf("advance: %v", err)
	}
	drainPipeline(t, ctx, host, settler)
	skipped, err := runner.RunMarket(ctx, mkt.ID)
	if err != nil || !skipped.Skipped || client.callCount() != 1 {
		t.Fatalf("pre_open must be skipped: %+v calls=%d err=%v", skipped, client.callCount(), err)
	}
	if _, err := svc.SetMarketPhase(ctx, mkt.ID, "continuous", 1, "phase-day2"); err != nil {
		t.Fatal(err)
	}
	drainPipeline(t, ctx, host, settler)
	// Give the account sellable day2 shares (300) and return a SELL signal.
	var accountID string
	if err := pool.QueryRow(ctx, `SELECT id::text FROM market.accounts WHERE market_id=$1 AND user_id=$2`,
		uuidParam(mkt.ID), userID).Scan(&accountID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.IssueInitialShares(ctx, IssueInitialSharesRequest{
		MarketID: mkt.ID, AccountID: accountID, Symbol: "600519", Qty: 300,
		BuyDate: "2026-12-25", SellableDate: "2026-12-25",
	}); err != nil {
		t.Fatal(err)
	}
	client.decideFn = func(req StrategyDecisionRequest) (StrategyDecisionResponse, error) {
		return StrategyDecisionResponse{OK: true, Signals: []StrategySignal{{Side: "sell", Reason: "death cross"}}}, nil
	}
	res, err = runner.RunMarket(ctx, mkt.ID)
	if err != nil || res.Ran != 1 || res.Placed != 1 {
		t.Fatalf("day2 result = %+v err=%v", res, err)
	}
	req2 := client.lastCall()
	if req2.DecisionDate != "2026-12-25" || req2.AnchorDate != "2026-12-24" || req2.AnchorPrevCloseCents != 1000 ||
		len(req2.MarketBars) != 0 || req2.Account.PositionShares != 300 {
		t.Fatalf("day2 request = %+v", req2)
	}
	// Market day2 prev close is day1's close (none traded -> prev_close 1000); limit down 900.
	var sellSide, sellType, sellTIF string
	var sellPrice, sellQty int64
	if err := pool.QueryRow(ctx, `
		SELECT side, order_type, tif, COALESCE(price,0), qty FROM market.orders
		WHERE market_id=$1 AND account_id=$2 AND trade_date='2026-12-25'`,
		uuidParam(mkt.ID), uuidParam(accountID)).Scan(&sellSide, &sellType, &sellTIF, &sellPrice, &sellQty); err != nil {
		t.Fatal(err)
	}
	if sellSide != "sell" || sellType != "limit" || sellTIF != "ioc" || sellPrice != 900 || sellQty != 300 {
		t.Fatalf("strategy sell order = %s/%s/%s %d x %d", sellSide, sellType, sellTIF, sellPrice, sellQty)
	}
	drainPipeline(t, ctx, host, settler)
	assertReconciles(t, ctx, svc, mkt.ID)
}

func TestStrategyRunnerSellOnlySellableAndFailureIsolation(t *testing.T) {
	ctx := context.Background()
	pool := newTestDB(t)
	svc := NewService(pool)
	mkt, err := svc.CreateSeason(ctx, CreateSeasonRequest{
		Name: "S2d isolation", SeasonNo: 1, StartDate: "2026-12-24", EndDate: "2026-12-24",
		TradingDays: []string{"2026-12-24"},
		Symbols:     []SeasonSymbolRequest{{Symbol: "600519", ShardID: 0, PrevCloseCents: 1000, IssuedShares: 1_000_000, FloatShares: 1_000_000}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.OpenMarket(ctx, mkt.ID, "continuous", 1, "open"); err != nil {
		t.Fatal(err)
	}
	ensureStrategyPublicTables(t, svc)
	// Three accounts: locked-holder (sell skipped), failing strategy, working buyer.
	lockedU := insertTestUser(t, ctx, svc, "s2d-locked@example.com")
	failU := insertTestUser(t, ctx, svc, "s2d-fail@example.com")
	okU := insertTestUser(t, ctx, svc, "s2d-ok@example.com")
	sellerU := insertTestUser(t, ctx, svc, "s2d-seller@example.com")
	lockedAcct, _, _ := svc.JoinSeason(ctx, mkt.ID, lockedU, "j-locked")
	failAcct, _, _ := svc.JoinSeason(ctx, mkt.ID, failU, "j-fail")
	okAcct, _, _ := svc.JoinSeason(ctx, mkt.ID, okU, "j-ok")
	sellerAcct, _, _ := svc.JoinSeason(ctx, mkt.ID, sellerU, "j-seller")
	if _, err := svc.IssueInitialShares(ctx, IssueInitialSharesRequest{
		MarketID: mkt.ID, AccountID: sellerAcct.AccountID, Symbol: "600519", Qty: 1000,
		BuyDate: "2026-12-24", SellableDate: "2026-12-24",
	}); err != nil {
		t.Fatal(err)
	}
	fxLocked := insertStrategyFixture(t, svc, lockedU, "600519", `{}`)
	fxFail := insertStrategyFixture(t, svc, failU, "600519", `{}`)
	fxOK := insertStrategyFixture(t, svc, okU, "600519", `{}`)
	if _, err := svc.BindStrategy(ctx, BindStrategyRequest{MarketID: mkt.ID, StrategyID: fxLocked.StrategyID, StrategyVersion: 1, BacktestRunID: fxLocked.BacktestID, ActorUserID: lockedU}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.BindStrategy(ctx, BindStrategyRequest{MarketID: mkt.ID, StrategyID: fxFail.StrategyID, StrategyVersion: 1, BacktestRunID: fxFail.BacktestID, ActorUserID: failU}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.BindStrategy(ctx, BindStrategyRequest{MarketID: mkt.ID, StrategyID: fxOK.StrategyID, StrategyVersion: 1, BacktestRunID: fxOK.BacktestID, ActorUserID: okU}); err != nil {
		t.Fatal(err)
	}
	host := startHost(t, svc, mkt.ID, "leader-strategy-iso", 5)
	settler := NewSettler(pool)
	drainPipeline(t, ctx, host, settler)
	// locked-holder buys 100 shares today -> T+1 locked (available 0).
	if _, err := svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: mkt.ID, AccountID: sellerAcct.AccountID, ClientOrderID: "iso-sell",
		Symbol: "600519", Side: domain.SideSell, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1000, Qty: 100,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: mkt.ID, AccountID: lockedAcct.AccountID, ClientOrderID: "iso-buy-locked",
		Symbol: "600519", Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1000, Qty: 100,
	}); err != nil {
		t.Fatal(err)
	}
	drainPipeline(t, ctx, host, settler)
	var avail, total int64
	if err := pool.QueryRow(ctx, `SELECT total_qty, available_qty FROM market.positions WHERE account_id=$1 AND symbol='600519'`,
		uuidParam(lockedAcct.AccountID)).Scan(&total, &avail); err != nil {
		t.Fatal(err)
	}
	if total != 100 || avail != 0 {
		t.Fatalf("locked holder position total=%d avail=%d", total, avail)
	}
	client := &fakeStrategyClient{}
	client.decideFn = func(req StrategyDecisionRequest) (StrategyDecisionResponse, error) {
		switch req.StrategyID {
		case fxLocked.StrategyID:
			return StrategyDecisionResponse{OK: true, Signals: []StrategySignal{{Side: "sell", Reason: "exit"}}}, nil
		case fxFail.StrategyID:
			return StrategyDecisionResponse{OK: false, Error: &StrategyDecisionError{Code: "STRATEGY_REJECTED", Message: "boom", Line: 3}}, nil
		default:
			return StrategyDecisionResponse{OK: true, Signals: []StrategySignal{{Side: "buy", Reason: "entry"}}}, nil
		}
	}
	runner := NewStrategyRunner(pool, client)
	res, err := runner.RunMarket(ctx, mkt.ID)
	if err != nil {
		t.Fatalf("RunMarket: %v", err)
	}
	if res.Bindings != 3 || res.Ran != 3 || res.Failed != 1 || res.Placed != 1 || res.Rejected != 0 {
		t.Fatalf("isolation result = %+v", res)
	}
	// Locked holder: signal skipped (no order); T+1 respected.
	var lockedOrders int
	_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.orders WHERE account_id=$1 AND origin='strategy'`,
		uuidParam(lockedAcct.AccountID)).Scan(&lockedOrders)
	if lockedOrders != 0 {
		t.Fatalf("locked holder strategy orders = %d want 0", lockedOrders)
	}
	var sigJSON string
	if err := pool.QueryRow(ctx, `
		SELECT signals::text FROM market.strategy_runs
		WHERE binding_id=(SELECT binding_id FROM market.strategy_runs WHERE account_id=$1)`,
		uuidParam(lockedAcct.AccountID)).Scan(&sigJSON); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sigJSON, "no_sellable_shares") || !strings.Contains(sigJSON, `"status": "skipped"`) {
		t.Fatalf("locked holder signals = %s", sigJSON)
	}
	// Failing strategy records failed run but does not block others.
	var failStatus, failCode, failMsg string
	if err := pool.QueryRow(ctx, `
		SELECT status, error_code, error_message FROM market.strategy_runs WHERE account_id=$1`,
		uuidParam(failAcct.AccountID)).Scan(&failStatus, &failCode, &failMsg); err != nil {
		t.Fatal(err)
	}
	if failStatus != "failed" || failCode != "STRATEGY_REJECTED" || !strings.Contains(failMsg, "line 3") || !strings.Contains(failMsg, "boom") {
		t.Fatalf("failed run = %s/%s/%s", failStatus, failCode, failMsg)
	}
	// Working buyer placed a strategy order; manual trading still works for the failed account.
	var okOrders int
	_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.orders WHERE account_id=$1 AND origin='strategy'`,
		uuidParam(okAcct.AccountID)).Scan(&okOrders)
	if okOrders != 1 {
		t.Fatalf("ok account strategy orders = %d want 1", okOrders)
	}
	manual, err := svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: mkt.ID, AccountID: failAcct.AccountID, ClientOrderID: "manual-after-fail",
		Symbol: "600519", Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1000, Qty: 100,
	})
	if err != nil || manual.Status != domain.StatusQueued {
		t.Fatalf("manual order after strategy failure = %+v err=%v", manual, err)
	}
	drainPipeline(t, ctx, host, settler)
	assertReconciles(t, ctx, svc, mkt.ID)
}

func TestStrategyRunnerBusinessRejectionAndRevokedBinding(t *testing.T) {
	ctx := context.Background()
	pool := newTestDB(t)
	svc := NewService(pool)
	mkt, err := svc.CreateSeason(ctx, CreateSeasonRequest{
		Name: "S2d risk+revoke", SeasonNo: 1, StartDate: "2026-12-24", EndDate: "2026-12-24",
		TradingDays: []string{"2026-12-24"},
		Rules: map[string]any{"risk_limits": map[string]any{
			"default": map[string]any{"max_order_value_cents": 1_000_000},
		}},
		Symbols: []SeasonSymbolRequest{{Symbol: "600519", ShardID: 0, PrevCloseCents: 1000, IssuedShares: 1_000_000, FloatShares: 1_000_000}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.OpenMarket(ctx, mkt.ID, "continuous", 1, "open"); err != nil {
		t.Fatal(err)
	}
	ensureStrategyPublicTables(t, svc)
	userID := insertTestUser(t, ctx, svc, "s2d-risky@example.com")
	acct, _, _ := svc.JoinSeason(ctx, mkt.ID, userID, "join-risk")
	fx := insertStrategyFixture(t, svc, userID, "600519", `{}`)
	binding, err := svc.BindStrategy(ctx, BindStrategyRequest{MarketID: mkt.ID, StrategyID: fx.StrategyID, StrategyVersion: 1, BacktestRunID: fx.BacktestID, ActorUserID: userID})
	if err != nil {
		t.Fatal(err)
	}
	client := &fakeStrategyClient{}
	client.decideFn = func(req StrategyDecisionRequest) (StrategyDecisionResponse, error) {
		return StrategyDecisionResponse{OK: true, Signals: []StrategySignal{{Side: "buy", Reason: "too big"}}}, nil
	}
	runner := NewStrategyRunner(pool, client)
	res, err := runner.RunMarket(ctx, mkt.ID)
	if err != nil || res.Ran != 1 || res.Placed != 0 || res.Rejected != 1 {
		t.Fatalf("risk reject result = %+v err=%v", res, err)
	}
	var status, rejectCode, sigJSON string
	if err := pool.QueryRow(ctx, `
		SELECT status, signals::text FROM market.strategy_runs WHERE account_id=$1`, uuidParam(acct.AccountID)).Scan(&status, &sigJSON); err != nil {
		t.Fatal(err)
	}
	if status != "done" || !strings.Contains(sigJSON, `"status": "rejected"`) || !strings.Contains(sigJSON, "REJECT_RISK_LIMIT") {
		t.Fatalf("risk-rejected run status=%s signals=%s", status, sigJSON)
	}
	if err := pool.QueryRow(ctx, `
		SELECT reject_code FROM market.orders WHERE account_id=$1`, uuidParam(acct.AccountID)).Scan(&rejectCode); err != nil {
		t.Fatal(err)
	}
	if rejectCode != string(domain.RejectRiskLimit) {
		t.Fatalf("strategy order reject code = %s", rejectCode)
	}
	// A revoked binding produces no new run/order.
	if _, err := svc.RevokeStrategyBinding(ctx, mkt.ID, userID, binding.BindingID, "revoke"); err != nil {
		t.Fatal(err)
	}
	// Next trade date via a second day would prove no runs; same day already done, so check
	// MarketsWithPendingStrategy excludes markets whose only binding is revoked.
	markets, err := runner.MarketsWithPendingStrategy(ctx)
	if err != nil || len(markets) != 0 {
		t.Fatalf("pending strategy markets = %v err=%v", markets, err)
	}
	// Legacy/unknown backtest symbol fails closed into a failed run.
	ensureStrategyPublicTables(t, svc)
	otherU := insertTestUser(t, ctx, svc, "s2d-nosym@example.com")
	otherAcct, _, _ := svc.JoinSeason(ctx, mkt.ID, otherU, "j-nosym")
	fx2 := insertStrategyFixture(t, svc, otherU, "600519", `{}`)
	if _, err := pool.Exec(ctx, `UPDATE public.backtest_runs SET request='{}'::jsonb, report='{"metrics":{},"equity_curve":[]}'::jsonb WHERE id=$1`,
		uuidParam(fx2.BacktestID)); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.BindStrategy(ctx, BindStrategyRequest{MarketID: mkt.ID, StrategyID: fx2.StrategyID, StrategyVersion: 1, BacktestRunID: fx2.BacktestID, ActorUserID: otherU}); err != nil {
		t.Fatal(err)
	}
	res, err = runner.RunMarket(ctx, mkt.ID)
	if err != nil || res.Ran != 1 || res.Failed != 1 {
		t.Fatalf("missing symbol result = %+v err=%v", res, err)
	}
	var errCode string
	if err := pool.QueryRow(ctx, `SELECT error_code FROM market.strategy_runs WHERE account_id=$1`,
		uuidParam(otherAcct.AccountID)).Scan(&errCode); err != nil {
		t.Fatal(err)
	}
	if errCode != "BACKTEST_SYMBOL_MISSING" {
		t.Fatalf("missing symbol error_code = %s", errCode)
	}
}

func TestStrategyRunnerMarketBarsAndStaleClaimReclaim(t *testing.T) {
	ctx := context.Background()
	pool := newTestDB(t)
	svc := NewService(pool)
	mkt, err := svc.CreateSeason(ctx, CreateSeasonRequest{
		Name: "S2d bars", SeasonNo: 1, StartDate: "2026-12-24", EndDate: "2026-12-25",
		TradingDays: []string{"2026-12-24", "2026-12-25"},
		Symbols:     []SeasonSymbolRequest{{Symbol: "600519", ShardID: 0, PrevCloseCents: 1000, IssuedShares: 1_000_000, FloatShares: 1_000_000}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.OpenMarket(ctx, mkt.ID, "continuous", 1, "open"); err != nil {
		t.Fatal(err)
	}
	ensureStrategyPublicTables(t, svc)
	buyerU := insertTestUser(t, ctx, svc, "s2d-bars-buyer@example.com")
	sellerU := insertTestUser(t, ctx, svc, "s2d-bars-seller@example.com")
	buyer, _, _ := svc.JoinSeason(ctx, mkt.ID, buyerU, "j-buyer")
	seller, _, _ := svc.JoinSeason(ctx, mkt.ID, sellerU, "j-seller")
	if _, err := svc.IssueInitialShares(ctx, IssueInitialSharesRequest{
		MarketID: mkt.ID, AccountID: seller.AccountID, Symbol: "600519", Qty: 1000,
		BuyDate: "2026-12-24", SellableDate: "2026-12-24",
	}); err != nil {
		t.Fatal(err)
	}
	fx := insertStrategyFixture(t, svc, buyerU, "600519", `{}`)
	binding, err := svc.BindStrategy(ctx, BindStrategyRequest{MarketID: mkt.ID, StrategyID: fx.StrategyID, StrategyVersion: 1, BacktestRunID: fx.BacktestID, ActorUserID: buyerU})
	if err != nil {
		t.Fatal(err)
	}
	host := startHost(t, svc, mkt.ID, "leader-bars", 5)
	settler := NewSettler(pool)
	drainPipeline(t, ctx, host, settler)
	// Day1 trade at 1000 establishes symbol_days OHLCV for the next day's strategy history.
	if _, err := svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: mkt.ID, AccountID: seller.AccountID, ClientOrderID: "bars-sell",
		Symbol: "600519", Side: domain.SideSell, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1000, Qty: 500,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: mkt.ID, AccountID: buyer.AccountID, ClientOrderID: "bars-buy",
		Symbol: "600519", Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1000, Qty: 100,
	}); err != nil {
		t.Fatal(err)
	}
	drainPipeline(t, ctx, host, settler)
	if _, err := svc.RequestCancel(ctx, mkt.ID, seller.AccountID, mustOpenOrder(t, ctx, svc, mkt.ID, seller.AccountID)); err != nil {
		t.Fatal(err)
	}
	drainPipeline(t, ctx, host, settler)
	closed, err := svc.CloseMarketDay(ctx, mkt.ID, 0, "close-day1", func(c context.Context, _ string) error {
		for {
			n, err := host.ProcessAll(c, 0)
			if err != nil {
				return err
			}
			s, err := settler.ProcessAll(c)
			if err != nil {
				return err
			}
			if n == 0 && s == 0 {
				return nil
			}
		}
	})
	if err != nil || closed.Reconciliation == nil || !closed.Reconciliation.Passed {
		t.Fatalf("close day1 = %+v err=%v", closed, err)
	}
	if _, err := svc.AdvanceTradingDay(ctx, mkt.ID, 1, "advance"); err != nil {
		t.Fatal(err)
	}
	drainPipeline(t, ctx, host, settler)
	// RunMarket must run day1 (pre_open skipped after advance; set continuous).
	if _, err := svc.SetMarketPhase(ctx, mkt.ID, "continuous", 1, "phase"); err != nil {
		t.Fatal(err)
	}
	drainPipeline(t, ctx, host, settler)
	// Simulate a crashed runner claim (running row older than ClaimTTL) for day2.
	if _, err := pool.Exec(ctx, `
		INSERT INTO market.strategy_runs (id, market_id, binding_id, account_id, trade_date, decision_time, status, started_at)
		VALUES ($1, $2, $3, $4, '2026-12-25', 'pre_open', 'running', now() - interval '10 minutes')`,
		uuidParam(NewUUID()), uuidParam(mkt.ID), uuidParam(binding.BindingID), uuidParam(buyer.AccountID)); err != nil {
		t.Fatal(err)
	}
	client := &fakeStrategyClient{}
	client.decideFn = func(req StrategyDecisionRequest) (StrategyDecisionResponse, error) {
		return StrategyDecisionResponse{OK: true, Signals: []StrategySignal{}}, nil
	}
	runner := NewStrategyRunner(pool, client)
	res, err := runner.RunMarket(ctx, mkt.ID)
	if err != nil || res.Ran != 1 || res.Failed != 0 || res.Placed != 0 {
		t.Fatalf("reclaim run = %+v err=%v", res, err)
	}
	req := client.lastCall()
	if req.DecisionDate != "2026-12-25" || req.AnchorDate != "2026-12-24" || req.AnchorPrevCloseCents != 1000 {
		t.Fatalf("day2 request header = %+v", req)
	}
	if len(req.MarketBars) != 1 {
		t.Fatalf("day2 market bars = %+v", req.MarketBars)
	}
	bar := req.MarketBars[0]
	if bar.TradeDate != "2026-12-24" || bar.OpenCents != 1000 || bar.HighCents != 1000 ||
		bar.LowCents != 1000 || bar.CloseCents != 1000 || bar.Volume != 100 {
		t.Fatalf("day2 market bar = %+v", bar)
	}
	var status string
	if err := pool.QueryRow(ctx, `SELECT status FROM market.strategy_runs WHERE binding_id=$1 AND trade_date='2026-12-25'`,
		uuidParam(binding.BindingID)).Scan(&status); err != nil || status != "done" {
		t.Fatalf("reclaimed run status=%s err=%v", status, err)
	}
	assertReconciles(t, ctx, svc, mkt.ID)
}

func mustOpenOrder(t *testing.T, ctx context.Context, svc *Service, marketID, accountID string) string {
	t.Helper()
	var id string
	if err := svc.Pool.QueryRow(ctx, `
		SELECT id::text FROM market.orders
		WHERE market_id=$1 AND account_id=$2 AND status IN ('OPEN','PARTIALLY_FILLED','QUEUED')
		ORDER BY id LIMIT 1`, uuidParam(marketID), uuidParam(accountID)).Scan(&id); err != nil {
		t.Fatalf("open order lookup: %v", err)
	}
	return id
}
