package marketpg

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"quantsage/market/internal/ai"
	"quantsage/market/internal/domain"
)

type aiTestWorld struct {
	svc      *Service
	marketID string
	host     *EngineHost
	settler  *Settler
}

func newAITestWorld(t *testing.T, days []string, targets []AIPopulationTarget, openPhase string) *aiTestWorld {
	t.Helper()
	pool := newTestDB(t)
	ctx := context.Background()
	svc := NewService(pool)
	mkt, err := svc.CreateSeason(ctx, CreateSeasonRequest{
		Name: "S2b test", SeasonNo: 1, StartDate: days[0], EndDate: days[len(days)-1],
		TradingDays: days,
		Symbols: []SeasonSymbolRequest{{
			Symbol: "600519", ShardID: 0, PrevCloseCents: 1000,
			IssuedShares: 1_000_000, FloatShares: 1_000_000,
		}},
	})
	if err != nil {
		t.Fatalf("CreateSeason: %v", err)
	}
	if _, err := svc.PutAIPopulation(ctx, mkt.ID, 0, targets, "test population", 1, "put-ai"); err != nil {
		t.Fatalf("PutAIPopulation: %v", err)
	}
	if _, err := svc.OpenMarket(ctx, mkt.ID, openPhase, 1, "open"); err != nil {
		t.Fatalf("OpenMarket: %v", err)
	}
	host := startHost(t, svc, mkt.ID, "leader-ai", 5)
	settler := NewSettler(pool)
	drainPipeline(t, ctx, host, settler)
	return &aiTestWorld{svc: svc, marketID: mkt.ID, host: host, settler: settler}
}

func (w *aiTestWorld) drain(t *testing.T) {
	t.Helper()
	drainPipeline(t, context.Background(), w.host, w.settler)
}

func (w *aiTestWorld) drainFunc() DrainFunc {
	return func(ctx context.Context, _ string) error {
		for {
			n, err := w.host.ProcessAll(ctx, 0)
			if err != nil {
				return err
			}
			s, err := w.settler.ProcessAll(ctx)
			if err != nil {
				return err
			}
			if n == 0 && s == 0 {
				return nil
			}
		}
	}
}

func (w *aiTestWorld) closeDay(t *testing.T, requestID string) CloseDayResult {
	t.Helper()
	res, err := w.svc.CloseMarketDay(context.Background(), w.marketID, 0, requestID, w.drainFunc())
	if err != nil {
		t.Fatalf("CloseMarketDay %s: %v", requestID, err)
	}
	if res.Reconciliation == nil || !res.Reconciliation.Passed {
		t.Fatalf("close %s reconciliation = %+v", requestID, res.Reconciliation)
	}
	return res
}

func TestAIPopulationBoundaryApplyFundRetireAndSettle(t *testing.T) {
	ctx := context.Background()
	pool := newTestDB(t)
	svc := NewService(pool)
	mkt, err := svc.CreateSeason(ctx, CreateSeasonRequest{
		Name: "AI boundary", SeasonNo: 1, StartDate: "2026-12-24", EndDate: "2026-12-25",
		TradingDays: []string{"2026-12-24", "2026-12-25"},
		Symbols: []SeasonSymbolRequest{{
			Symbol: "600519", ShardID: 0, PrevCloseCents: 1000,
			IssuedShares: 1_000_000, FloatShares: 1_000_000,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	state, err := svc.GetAIPopulation(ctx, mkt.ID)
	if err != nil || state.Version != 0 || len(state.Targets) != 0 {
		t.Fatalf("initial population = %+v err=%v", state, err)
	}
	makerCfg, _ := ai.DefaultConfig("market_maker", "steady")
	retailCfg, _ := ai.DefaultConfig("retail", "conservative")
	retailCfg.InitialCapitalCents = 50_000_000
	targets := []AIPopulationTarget{
		{Identity: "retail", Style: "conservative", Count: 2, Config: &retailCfg},
		{Identity: "market_maker", Style: "steady", Count: 1, Config: &makerCfg},
	}
	state, err = svc.PutAIPopulation(ctx, mkt.ID, 0, targets, "first config", 1, "put-1")
	if err != nil {
		t.Fatal(err)
	}
	if state.Version != 1 || state.AppliedVersion != 0 || len(state.Targets) != 2 ||
		state.Targets[0].Config == nil || state.Targets[0].Config.Version == "" {
		t.Fatalf("put state = %+v", state)
	}
	if _, err := svc.PutAIPopulation(ctx, mkt.ID, 0, targets, "stale", 1, "put-stale"); !errors.Is(err, ErrAIPopulationConflict) {
		t.Fatalf("stale version err = %v", err)
	}
	if _, err := svc.PutAIPopulation(ctx, mkt.ID, 1, []AIPopulationTarget{{Identity: "nope", Style: "steady", Count: 1}}, "", 1, "bad"); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("invalid target err = %v", err)
	}
	if _, err := svc.PutAIPopulation(ctx, mkt.ID, 1, []AIPopulationTarget{
		{Identity: "retail", Style: "steady", Count: 1}, {Identity: "retail", Style: "steady", Count: 2},
	}, "", 1, "dup"); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("duplicate pair err = %v", err)
	}

	if _, err := svc.OpenMarket(ctx, mkt.ID, "continuous", 1, "open"); err != nil {
		t.Fatalf("OpenMarket: %v", err)
	}
	list, err := svc.ListAIParticipants(ctx, mkt.ID)
	if err != nil || len(list) != 3 {
		t.Fatalf("after open list = %+v err=%v", list, err)
	}
	names := map[string]bool{}
	for _, p := range list {
		names[p.Name] = true
		if p.Status != "active" || p.Seed == 0 || len(p.Config) == 0 {
			t.Fatalf("participant row = %+v", p)
		}
	}
	for _, want := range []string{"AI 散户·保守型", "AI 散户·保守型 #02", "AI 做市商·稳健型"} {
		if !names[want] {
			t.Fatalf("missing AI name %q in %v", want, names)
		}
	}
	var applied int
	if err := pool.QueryRow(ctx, `SELECT applied_version FROM market.ai_population_config WHERE market_id=$1`,
		uuidParam(mkt.ID)).Scan(&applied); err != nil || applied != 1 {
		t.Fatalf("applied_version = %d err=%v", applied, err)
	}
	var genesisCount, allocCount int
	if err := pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.ledger_tx WHERE market_id=$1 AND tx_type='genesis_funding'`,
		uuidParam(mkt.ID)).Scan(&genesisCount); err != nil || genesisCount != 3 {
		t.Fatalf("genesis tx count = %d err=%v", genesisCount, err)
	}
	if err := pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.ledger_tx WHERE market_id=$1 AND tx_type='initial_allocation'`,
		uuidParam(mkt.ID)).Scan(&allocCount); err != nil || allocCount != 1 {
		t.Fatalf("initial allocation count = %d err=%v", allocCount, err)
	}
	var makerAccount, makerQty, makerLot int64
	var makerStatus string
	for _, p := range list {
		if p.Name != "AI 做市商·稳健型" {
			continue
		}
		makerStatus = p.Status
		if err := pool.QueryRow(ctx, `
			SELECT a.initial_capital, p.total_qty, l.unlocked_qty
			FROM market.accounts a
			LEFT JOIN market.positions p ON p.account_id=a.id AND p.symbol='600519'
			LEFT JOIN market.position_lots l ON l.account_id=a.id AND l.symbol='600519'
			WHERE a.id=$1`, uuidParam(p.AccountID)).Scan(&makerAccount, &makerQty, &makerLot); err != nil {
			t.Fatal(err)
		}
		if got := balanceOf(t, ctx, svc, participantCashLedgerID(mkt.ID, p.AccountID), "available"); got != makerCfg.InitialCapitalCents {
			t.Fatalf("maker cash = %d want %d", got, makerCfg.InitialCapitalCents)
		}
	}
	if makerStatus != "active" || makerQty <= 0 || makerQty != makerLot || makerQty%domain.LotSize != 0 {
		t.Fatalf("maker inventory qty=%d lot=%d status=%s account=%d", makerQty, makerLot, makerStatus, makerAccount)
	}
	if got := balanceOf(t, ctx, svc, securitiesIssuerLedgerID(mkt.ID, "600519"), "available"); got != -makerQty {
		t.Fatalf("securities issuer = %d want %d", got, -makerQty)
	}
	assertReconciles(t, ctx, svc, mkt.ID)
	// Re-opening is idempotent and does not duplicate AI accounts.
	replay, err := svc.OpenMarket(ctx, mkt.ID, "continuous", 1, "open")
	if err != nil || !replay.Replayed {
		t.Fatalf("open replay = %+v err=%v", replay, err)
	}
	list, _ = svc.ListAIParticipants(ctx, mkt.ID)
	if len(list) != 3 {
		t.Fatalf("reopen duplicated AI: %d", len(list))
	}

	// Change targets mid-day: not applied until the next trading day boundary.
	instCfg, _ := ai.DefaultConfig("institution", "trend")
	newTargets := []AIPopulationTarget{
		{Identity: "retail", Style: "conservative", Count: 1, Config: &retailCfg},
		{Identity: "market_maker", Style: "steady", Count: 0, Config: &makerCfg},
		{Identity: "institution", Style: "trend", Count: 1, Config: &instCfg},
	}
	state, err = svc.PutAIPopulation(ctx, mkt.ID, 1, newTargets, "day2 change", 1, "put-2")
	if err != nil || state.Version != 2 || state.AppliedVersion != 1 {
		t.Fatalf("put-2 state = %+v err=%v", state, err)
	}
	list, _ = svc.ListAIParticipants(ctx, mkt.ID)
	if len(list) != 3 {
		t.Fatalf("targets must not apply mid-day: %d", len(list))
	}
	host := startHost(t, svc, mkt.ID, "leader-ai-boundary", 5)
	settler := NewSettler(pool)
	drainPipeline(t, ctx, host, settler)
	w := &aiTestWorld{svc: svc, marketID: mkt.ID, host: host, settler: settler}
	w.closeDay(t, "close-day1")
	if _, err := svc.AdvanceTradingDay(ctx, mkt.ID, 1, "next-day"); err != nil {
		t.Fatalf("AdvanceTradingDay: %v", err)
	}
	w.drain(t)
	list, _ = svc.ListAIParticipants(ctx, mkt.ID)
	if len(list) != 4 {
		t.Fatalf("after boundary list len = %d want 4: %+v", len(list), list)
	}
	byGroupStatus := map[string]int{}
	var retiredMaker *AIParticipantView
	for i := range list {
		p := &list[i]
		byGroupStatus[p.Identity+"/"+p.Style+"/"+p.Status]++
		if p.Identity == "market_maker" {
			retiredMaker = p
		}
		if p.Identity == "institution" && (p.Name != "AI 机构·趋势型" || p.Status != "active") {
			t.Fatalf("new institution AI = %+v", p)
		}
	}
	if byGroupStatus["retail/conservative/active"] != 1 || byGroupStatus["retail/conservative/retired"] != 1 ||
		byGroupStatus["market_maker/steady/retired"] != 1 || byGroupStatus["institution/trend/active"] != 1 {
		t.Fatalf("group/status counts = %v", byGroupStatus)
	}
	if retiredMaker == nil {
		t.Fatal("retired maker missing")
	}
	var retStatus string
	var retQty, retLot int64
	if err := pool.QueryRow(ctx, `
		SELECT a.status, p.total_qty, l.unlocked_qty
		FROM market.accounts a
		JOIN market.positions p ON p.account_id=a.id AND p.symbol='600519'
		JOIN market.position_lots l ON l.account_id=a.id AND l.symbol='600519'
		WHERE a.id=$1`, uuidParam(retiredMaker.AccountID)).Scan(&retStatus, &retQty, &retLot); err != nil {
		t.Fatal(err)
	}
	if retStatus != "retired" || retQty != makerQty || retLot != makerQty {
		t.Fatalf("retired maker account=%s qty=%d lot=%d", retStatus, retQty, retLot)
	}
	if got := balanceOf(t, ctx, svc, participantCashLedgerID(mkt.ID, retiredMaker.AccountID), "available"); got != makerCfg.InitialCapitalCents {
		t.Fatalf("retired maker cash = %d", got)
	}
	if got := balanceOf(t, ctx, svc, participantStockLedgerID(mkt.ID, retiredMaker.AccountID, "600519"), "available"); got != makerQty {
		t.Fatalf("retired maker stock = %d", got)
	}
	if err := pool.QueryRow(ctx, `SELECT applied_version FROM market.ai_population_config WHERE market_id=$1`,
		uuidParam(mkt.ID)).Scan(&applied); err != nil || applied != 2 {
		t.Fatalf("applied_version after boundary = %d err=%v", applied, err)
	}
	var createdAudits, retiredAudits, appliedAudits int
	_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.admin_audit WHERE market_id=$1 AND action='AI_CREATED'`, uuidParam(mkt.ID)).Scan(&createdAudits)
	_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.admin_audit WHERE market_id=$1 AND action='AI_RETIRED'`, uuidParam(mkt.ID)).Scan(&retiredAudits)
	_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.admin_audit WHERE market_id=$1 AND action='AI_POPULATION_APPLIED'`, uuidParam(mkt.ID)).Scan(&appliedAudits)
	if createdAudits != 4 || retiredAudits != 2 || appliedAudits != 2 {
		t.Fatalf("audits created=%d retired=%d applied=%d", createdAudits, retiredAudits, appliedAudits)
	}
	assertReconciles(t, ctx, svc, mkt.ID)

	// Finish day 2 and settle: retired accounts keep final snapshots and pass
	// the season_close funding / snapshot checks.
	if _, err := svc.SetMarketPhase(ctx, mkt.ID, "continuous", 1, "day2-phase"); err != nil {
		t.Fatalf("SetMarketPhase: %v", err)
	}
	w.drain(t)
	w.closeDay(t, "close-day2")
	if _, err := svc.SettleSeason(ctx, mkt.ID, 1, "settle-ai"); err != nil {
		t.Fatalf("SettleSeason with AI accounts: %v", err)
	}
}

func TestAIRunnerPlacesQuotesMatchesAndChargesFees(t *testing.T) {
	ctx := context.Background()
	makerCfg, _ := ai.DefaultConfig("market_maker", "steady")
	// This test isolates quote / match / requote mechanics; the S2c day
	// participation hard limit is exercised separately.
	makerCfg.MaxParticipationBps = 0
	// Start in pre_open to prove the runner skips non-tradable phases.
	world := newAITestWorld(t, []string{"2026-12-24", "2026-12-25"},
		[]AIPopulationTarget{{Identity: "market_maker", Style: "steady", Count: 1, Config: &makerCfg}}, "pre_open")
	pool := world.svc.Pool
	runner := NewAIRunner(pool)
	skipped, err := runner.RunMarket(ctx, world.marketID)
	if err != nil || !skipped.Skipped || skipped.Decisions != 0 {
		t.Fatalf("pre_open run = %+v err=%v", skipped, err)
	}
	var stateRows int
	_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.ai_runner_state`).Scan(&stateRows)
	if stateRows != 0 {
		t.Fatalf("skipped phase consumed decision_seq: %d rows", stateRows)
	}
	if _, err := world.svc.SetMarketPhase(ctx, world.marketID, "continuous", 0, "phase-cont"); err != nil {
		t.Fatal(err)
	}
	world.drain(t)

	res, err := runner.RunMarket(ctx, world.marketID)
	if err != nil {
		t.Fatalf("RunMarket: %v", err)
	}
	if res.Skipped || res.AIs != 1 || res.Decisions != 1 || res.Placed != 2 || res.Rejected != 0 || res.Errors != 0 {
		t.Fatalf("first AI cycle = %+v", res)
	}
	// Second cycle before engine processing sees matching queued quotes -> no
	// duplicate orders, but decision_seq still advances.
	res2, err := runner.RunMarket(ctx, world.marketID)
	if err != nil {
		t.Fatalf("RunMarket 2: %v", err)
	}
	if res2.Skipped || res2.Decisions != 1 || res2.Placed != 0 || res2.Cancelled != 0 {
		t.Fatalf("second AI cycle = %+v", res2)
	}
	var aiOrders int
	if err := pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.orders WHERE market_id=$1 AND origin='ai'`,
		uuidParam(world.marketID)).Scan(&aiOrders); err != nil {
		t.Fatal(err)
	}
	if aiOrders != 2 {
		t.Fatalf("ai orders = %d want 2", aiOrders)
	}
	var clientOrderID string
	if err := pool.QueryRow(ctx, `
		SELECT client_order_id FROM market.orders WHERE market_id=$1 AND origin='ai' ORDER BY client_order_id LIMIT 1`,
		uuidParam(world.marketID)).Scan(&clientOrderID); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(clientOrderID, "ai:") || len(clientOrderID) > 64 {
		t.Fatalf("ai client_order_id = %q", clientOrderID)
	}
	var seq int64
	if err := pool.QueryRow(ctx, `SELECT decision_seq FROM market.ai_runner_state`).Scan(&seq); err != nil || seq != 2 {
		t.Fatalf("decision_seq = %d err=%v", seq, err)
	}
	list, _ := world.svc.ListAIParticipants(ctx, world.marketID)
	if len(list) != 1 {
		t.Fatalf("participants = %d", len(list))
	}
	makerAccount := list[0].AccountID
	world.drain(t)
	var bidPrice, askPrice int64
	if err := pool.QueryRow(ctx, `
		SELECT COALESCE(MAX(price) FILTER (WHERE side='buy'), 0), COALESCE(MAX(price) FILTER (WHERE side='sell'), 0)
		FROM market.orders WHERE market_id=$1 AND origin='ai' AND status='OPEN'`,
		uuidParam(world.marketID)).Scan(&bidPrice, &askPrice); err != nil {
		t.Fatal(err)
	}
	if bidPrice <= 0 || askPrice <= bidPrice {
		t.Fatalf("maker open quotes bid=%d ask=%d", bidPrice, askPrice)
	}
	// A human sells into the maker bid: the trade goes through the standard
	// match / settle / fee path with the AI account as buyer.
	userID := insertTestUser(t, ctx, world.svc, "ai-human-seller@example.com")
	human, _, err := world.svc.JoinSeason(ctx, world.marketID, userID, "join-human")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := world.svc.IssueInitialShares(ctx, IssueInitialSharesRequest{
		MarketID: world.marketID, AccountID: human.AccountID, Symbol: "600519", Qty: 1000,
		BuyDate: "2026-12-24", SellableDate: "2026-12-24",
	}); err != nil {
		t.Fatal(err)
	}
	sell, err := world.svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: world.marketID, AccountID: human.AccountID, ClientOrderID: "human-sell-into-ai",
		Symbol: "600519", Side: domain.SideSell, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: bidPrice, Qty: 100,
	})
	if err != nil || sell.Status != domain.StatusQueued {
		t.Fatalf("human sell = %+v err=%v", sell, err)
	}
	world.drain(t)
	sv, _ := world.svc.GetOrder(ctx, sell.ID)
	if sv.Status != domain.StatusFilled {
		t.Fatalf("human sell after drain = %+v", sv)
	}
	var tradeCount, feeSum int
	var buyAccount string
	if err := pool.QueryRow(ctx, `
		SELECT COUNT(*), COALESCE(SUM(buy_commission + sell_commission + buy_stamp_tax + sell_stamp_tax), 0)::int,
		       COALESCE(MAX(buy_account_id::text), '')
		FROM market.trades WHERE market_id=$1`, uuidParam(world.marketID)).Scan(&tradeCount, &feeSum, &buyAccount); err != nil {
		t.Fatal(err)
	}
	if tradeCount != 1 || feeSum <= 0 || buyAccount != makerAccount {
		t.Fatalf("trade count=%d fees=%d buyAccount=%s want maker %s", tradeCount, feeSum, buyAccount, makerAccount)
	}
	var makerTotal, makerAvail, makerFrozen, makerLocked int64
	if err := pool.QueryRow(ctx, `
		SELECT total_qty, available_qty, frozen_qty, locked_qty FROM market.positions WHERE account_id=$1 AND symbol='600519'`,
		uuidParam(makerAccount)).Scan(&makerTotal, &makerAvail, &makerFrozen, &makerLocked); err != nil {
		t.Fatal(err)
	}
	if makerLocked != 100 || makerAvail <= 0 || makerTotal != makerAvail+makerFrozen+makerLocked || makerTotal != 10_100 {
		t.Fatalf("maker position total=%d avail=%d frozen=%d locked=%d", makerTotal, makerAvail, makerFrozen, makerLocked)
	}
	// Shift the public inside market with a resting human bid; the maker's old
	// quotes are stale and get cancelled this cycle, then replaced next cycle.
	humanBuy, err := world.svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: world.marketID, AccountID: human.AccountID, ClientOrderID: "human-buy-shift",
		Symbol: "600519", Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 999, Qty: 100,
	})
	if err != nil || humanBuy.Status != domain.StatusQueued {
		t.Fatalf("human shift buy = %+v err=%v", humanBuy, err)
	}
	world.drain(t)
	requote, err := runner.RunMarket(ctx, world.marketID)
	if err != nil || requote.Cancelled != 2 || requote.Placed != 0 || requote.Errors != 0 {
		t.Fatalf("requote cancel cycle = %+v err=%v", requote, err)
	}
	world.drain(t)
	replaced, err := runner.RunMarket(ctx, world.marketID)
	if err != nil || replaced.Placed != 2 || replaced.Errors != 0 {
		t.Fatalf("requote replace cycle = %+v err=%v", replaced, err)
	}
	world.drain(t)
	var openQuotes int
	if err := pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.orders
		WHERE market_id=$1 AND origin='ai' AND status='OPEN'`,
		uuidParam(world.marketID)).Scan(&openQuotes); err != nil {
		t.Fatal(err)
	}
	if openQuotes != 2 {
		t.Fatalf("open maker quotes after requote = %d want 2", openQuotes)
	}
	assertReconciles(t, ctx, world.svc, world.marketID)
}

func TestAIPublicViewIsolation(t *testing.T) {
	ctx := context.Background()
	retailCfg, _ := ai.DefaultConfig("retail", "conservative")
	world := newAITestWorld(t, []string{"2026-12-24", "2026-12-25"},
		[]AIPopulationTarget{{Identity: "retail", Style: "conservative", Count: 1, Config: &retailCfg}}, "continuous")
	pool := world.svc.Pool
	list, err := world.svc.ListAIParticipants(ctx, world.marketID)
	if err != nil || len(list) != 1 {
		t.Fatalf("participants = %+v err=%v", list, err)
	}
	aiAccount := list[0].AccountID
	userID := insertTestUser(t, ctx, world.svc, "ai-private-other@example.com")
	human, _, err := world.svc.JoinSeason(ctx, world.marketID, userID, "join-human-isolation")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := world.svc.IssueInitialShares(ctx, IssueInitialSharesRequest{
		MarketID: world.marketID, AccountID: human.AccountID, Symbol: "600519", Qty: 500,
		BuyDate: "2026-12-24", SellableDate: "2026-12-24",
	}); err != nil {
		t.Fatal(err)
	}
	humanOrder, err := world.svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: world.marketID, AccountID: human.AccountID, ClientOrderID: "human-private-order",
		Symbol: "600519", Side: domain.SideSell, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1020, Qty: 100,
	})
	if err != nil || humanOrder.Status != domain.StatusQueued {
		t.Fatalf("human order = %+v err=%v", humanOrder, err)
	}
	world.drain(t)
	// Insert a future-dated symbol_days row; the public view must not see it.
	if _, err := pool.Exec(ctx, `
		INSERT INTO market.symbol_days (market_id, symbol, trade_date, prev_close, limit_up, limit_down, open, high, low, close, status)
		VALUES ($1, '600519', '2027-01-01', 1000, 1100, 900, 1000, 1010, 990, 1005, 'active')`,
		uuidParam(world.marketID)); err != nil {
		t.Fatal(err)
	}
	view, err := world.svc.AIPublicView(ctx, world.marketID, aiAccount)
	if err != nil {
		t.Fatalf("AIPublicView: %v", err)
	}
	if view.TradeDate != "2026-12-24" || len(view.Symbols) != 1 {
		t.Fatalf("view header = %+v", view)
	}
	sym := view.Symbols[0]
	if sym.BestAskCents != 1020 || sym.BestAskQty != 100 {
		t.Fatalf("public orderbook best ask = %d/%d want 1020/100", sym.BestAskCents, sym.BestAskQty)
	}
	for _, b := range sym.Bars {
		if b.TradeDate > view.TradeDate {
			t.Fatalf("future bar leaked: %+v", b)
		}
	}
	if len(view.OpenOrders) != 0 || len(view.Positions) != 0 || view.CashAvailableCents <= 0 {
		t.Fatalf("AI own state should only include its own data: %+v", view)
	}
	raw, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, secret := range []string{human.AccountID, humanOrder.ID, "ai-private-other@example.com", "config", "seed"} {
		if strings.Contains(strings.ToLower(text), strings.ToLower(secret)) {
			t.Fatalf("public view leaked %q: %s", secret, text)
		}
	}
	if _, err := world.svc.AIPublicView(ctx, world.marketID, human.AccountID); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("non-AI account view err = %v", err)
	}
}
