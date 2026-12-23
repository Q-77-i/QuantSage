package marketpg

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"testing"

	"quantsage/market/internal/domain"
)

type s2aWorld struct {
	svc        *Service
	marketID   string
	symbol     string
	days       []string
	buyerUser  int64
	sellerUser int64
	buyerID    string
	sellerID   string
	host       *EngineHost
	settler    *Settler
}

func newS2AWorld(t *testing.T, days []string, rules map[string]any) *s2aWorld {
	t.Helper()
	pool := newTestDB(t)
	ctx := context.Background()
	svc := NewService(pool)
	mkt, err := svc.CreateSeason(ctx, CreateSeasonRequest{
		Name: "S2a test", SeasonNo: 1, StartDate: days[0], EndDate: days[len(days)-1],
		TradingDays: days, Rules: rules,
		Symbols: []SeasonSymbolRequest{{
			Symbol: "600519", ShardID: 0, PrevCloseCents: 1000,
			IssuedShares: 1_000_000, FloatShares: 1_000_000,
		}},
	})
	if err != nil {
		t.Fatalf("CreateSeason: %v", err)
	}
	if _, err := svc.OpenMarket(ctx, mkt.ID, "continuous", 0, "open"); err != nil {
		t.Fatalf("OpenMarket: %v", err)
	}
	buyerUser := insertTestUser(t, ctx, svc, "s2a-buyer@example.com")
	sellerUser := insertTestUser(t, ctx, svc, "s2a-seller@example.com")
	buyer, _, err := svc.JoinSeason(ctx, mkt.ID, buyerUser, "join-b")
	if err != nil {
		t.Fatalf("JoinSeason buyer: %v", err)
	}
	seller, _, err := svc.JoinSeason(ctx, mkt.ID, sellerUser, "join-s")
	if err != nil {
		t.Fatalf("JoinSeason seller: %v", err)
	}
	if _, err := svc.IssueInitialShares(ctx, IssueInitialSharesRequest{
		MarketID: mkt.ID, AccountID: seller.AccountID, Symbol: "600519", Qty: 200,
		BuyDate: days[0], SellableDate: days[0],
	}); err != nil {
		t.Fatalf("IssueInitialShares: %v", err)
	}
	host := startHost(t, svc, mkt.ID, "leader-s2a", 3)
	settler := NewSettler(pool)
	drainPipeline(t, ctx, host, settler)
	return &s2aWorld{
		svc: svc, marketID: mkt.ID, symbol: "600519", days: days,
		buyerUser: buyerUser, sellerUser: sellerUser, buyerID: buyer.AccountID, sellerID: seller.AccountID,
		host: host, settler: settler,
	}
}

func (w *s2aWorld) drain(t *testing.T) {
	t.Helper()
	drainPipeline(t, context.Background(), w.host, w.settler)
}

func (w *s2aWorld) drainFunc() DrainFunc {
	return func(ctx context.Context, _ string) error {
		for {
			n, err := w.host.ProcessAll(ctx, 0)
			if err != nil {
				return err
			}
			settled, err := w.settler.ProcessAll(ctx)
			if err != nil {
				return err
			}
			if n == 0 && settled == 0 {
				return nil
			}
		}
	}
}

func (w *s2aWorld) trade(t *testing.T, day int, client string, price, qty int64) (buyID, sellID string) {
	t.Helper()
	ctx := context.Background()
	buy, err := w.svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.buyerID, ClientOrderID: client + "-b",
		Symbol: w.symbol, Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: price, Qty: qty,
	})
	if err != nil || buy.Status != domain.StatusQueued {
		t.Fatalf("day%d buy submit = %+v err=%v", day, buy, err)
	}
	sell, err := w.svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.sellerID, ClientOrderID: client + "-s",
		Symbol: w.symbol, Side: domain.SideSell, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: price, Qty: qty,
	})
	if err != nil || sell.Status != domain.StatusQueued {
		t.Fatalf("day%d sell submit = %+v err=%v", day, sell, err)
	}
	w.drain(t)
	bv, _ := w.svc.GetOrder(ctx, buy.ID)
	sv, _ := w.svc.GetOrder(ctx, sell.ID)
	if bv.Status != domain.StatusFilled || sv.Status != domain.StatusFilled {
		t.Fatalf("day%d orders not filled: buy=%+v sell=%+v", day, bv, sv)
	}
	return buy.ID, sell.ID
}

func (w *s2aWorld) closeDay(t *testing.T, day int) CloseDayResult {
	t.Helper()
	res, err := w.svc.CloseMarketDay(context.Background(), w.marketID, 0, "close-day-"+w.days[day], w.drainFunc())
	if err != nil {
		t.Fatalf("CloseMarketDay day %d: %v", day, err)
	}
	if res.Reconciliation == nil || !res.Reconciliation.Passed {
		t.Fatalf("day %d close reconciliation = %+v", day, res.Reconciliation)
	}
	return res
}

func (w *s2aWorld) advance(t *testing.T, day int) NextDayResult {
	t.Helper()
	res, err := w.svc.AdvanceTradingDay(context.Background(), w.marketID, 0, "adv-"+w.days[day])
	if err != nil {
		t.Fatalf("AdvanceTradingDay: %v", err)
	}
	w.drain(t)
	return res
}

func TestAdvanceTradingDayUnlocksT1AndRollsEngine(t *testing.T) {
	w := newS2AWorld(t, []string{"2026-12-24", "2026-12-25"}, nil)
	ctx := context.Background()
	w.trade(t, 0, "d1", 1000, 100)

	var locked, avail int64
	if err := w.svc.Pool.QueryRow(ctx, `
		SELECT locked_qty, available_qty FROM market.positions WHERE account_id=$1 AND symbol=$2`,
		uuidParam(w.buyerID), w.symbol).Scan(&locked, &avail); err != nil {
		t.Fatal(err)
	}
	if locked != 100 || avail != 0 {
		t.Fatalf("buyer day1 locked/avail = %d/%d", locked, avail)
	}
	buyerCash := participantCashLedgerID(w.marketID, w.buyerID)
	buyerStock := participantStockLedgerID(w.marketID, w.buyerID, w.symbol)
	sellerStock := participantStockLedgerID(w.marketID, w.sellerID, w.symbol)
	if got := balanceOf(t, ctx, w.svc, buyerStock, "locked"); got != 100 {
		t.Fatalf("buyer stock locked = %d", got)
	}
	w.closeDay(t, 0)

	res, err := w.svc.AdvanceTradingDay(ctx, w.marketID, 0, "advance-1")
	if err != nil {
		t.Fatalf("AdvanceTradingDay: %v", err)
	}
	if res.TradeDate != "2026-12-25" || res.Phase != "pre_open" || res.Status != "trading" ||
		res.PreviousTradeDate != "2026-12-24" || res.Replayed {
		t.Fatalf("advance result = %+v", res)
	}
	if res.UnlockedLots != 1 || res.UnlockedShares != 100 {
		t.Fatalf("unlock result = %+v", res)
	}
	if err := w.svc.Pool.QueryRow(ctx, `
		SELECT locked_qty, available_qty FROM market.positions WHERE account_id=$1 AND symbol=$2`,
		uuidParam(w.buyerID), w.symbol).Scan(&locked, &avail); err != nil {
		t.Fatal(err)
	}
	if locked != 0 || avail != 100 {
		t.Fatalf("buyer day2 locked/avail = %d/%d", locked, avail)
	}
	if got := balanceOf(t, ctx, w.svc, buyerStock, "locked"); got != 0 {
		t.Fatalf("buyer stock ledger locked after unlock = %d", got)
	}
	if got := balanceOf(t, ctx, w.svc, buyerStock, "available"); got != 100 {
		t.Fatalf("buyer stock ledger available after unlock = %d", got)
	}
	// Seller's initial 200-share lot was already sellable and must not be
	// double-unlocked (100 remain after day1 sell).
	if got := balanceOf(t, ctx, w.svc, sellerStock, "available"); got != 100 {
		t.Fatalf("seller stock available after advance = %d", got)
	}
	var sellerUnlocked, sellerQty int64
	if err := w.svc.Pool.QueryRow(ctx, `
		SELECT unlocked_qty, qty FROM market.position_lots WHERE account_id=$1 AND symbol=$2`,
		uuidParam(w.sellerID), w.symbol).Scan(&sellerUnlocked, &sellerQty); err != nil {
		t.Fatal(err)
	}
	if sellerUnlocked != sellerQty {
		t.Fatalf("seller initial lot unlocked=%d qty=%d", sellerUnlocked, sellerQty)
	}
	var unlockTxs int
	if err := w.svc.Pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.ledger_tx WHERE market_id=$1 AND tx_type='unlock_t1'`,
		uuidParam(w.marketID)).Scan(&unlockTxs); err != nil {
		t.Fatal(err)
	}
	if unlockTxs != 1 {
		t.Fatalf("unlock_t1 txs = %d want 1", unlockTxs)
	}
	// Next day's band and trading day state.
	var prevClose, limitUp, limitDown int64
	var dayStatus, dayPhase string
	if err := w.svc.Pool.QueryRow(ctx, `
		SELECT prev_close, limit_up, limit_down, status FROM market.symbol_days
		WHERE market_id=$1 AND symbol=$2 AND trade_date=$3`,
		uuidParam(w.marketID), w.symbol, pgDateParam("2026-12-25")).Scan(
		&prevClose, &limitUp, &limitDown, &dayStatus); err != nil {
		t.Fatal(err)
	}
	if prevClose != 1000 || limitUp != 1100 || limitDown != 900 || dayStatus != "active" {
		t.Fatalf("next day symbol_days = prev=%d up=%d down=%d status=%s", prevClose, limitUp, limitDown, dayStatus)
	}
	if err := w.svc.Pool.QueryRow(ctx, `
		SELECT status, phase FROM market.trading_days WHERE market_id=$1 AND trade_date=$2`,
		uuidParam(w.marketID), pgDateParam("2026-12-25")).Scan(&dayStatus, &dayPhase); err != nil {
		t.Fatal(err)
	}
	if dayStatus != "open" || dayPhase != "pre_open" {
		t.Fatalf("next trading_days = %s/%s", dayStatus, dayPhase)
	}
	if got := balanceOf(t, ctx, w.svc, buyerCash, "available"); got <= 0 {
		t.Fatalf("buyer cash after advance = %d", got)
	}
	// Replay is idempotent.
	replay, err := w.svc.AdvanceTradingDay(ctx, w.marketID, 0, "advance-1-replay")
	if err != nil || !replay.Replayed || replay.TradeDate != "2026-12-25" || replay.Phase != "pre_open" {
		t.Fatalf("advance replay = %+v err=%v", replay, err)
	}
	// Buy-side T+1 shares are now sellable on day 2 through the normal flow.
	if _, err := w.svc.SetMarketPhase(ctx, w.marketID, "continuous", 0, "day2-phase"); err != nil {
		t.Fatalf("SetMarketPhase day2: %v", err)
	}
	w.drain(t)
	sell, err := w.svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.buyerID, ClientOrderID: "d2-buyer-sell",
		Symbol: w.symbol, Side: domain.SideSell, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1000, Qty: 100,
	})
	if err != nil || sell.Status != domain.StatusQueued {
		t.Fatalf("day2 buyer sell submit = %+v err=%v", sell, err)
	}
	buy, err := w.svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.sellerID, ClientOrderID: "d2-seller-buy",
		Symbol: w.symbol, Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1000, Qty: 100,
	})
	if err != nil || buy.Status != domain.StatusQueued {
		t.Fatalf("day2 seller buy submit = %+v err=%v", buy, err)
	}
	w.drain(t)
	sv, _ := w.svc.GetOrder(ctx, sell.ID)
	if sv.Status != domain.StatusFilled {
		t.Fatalf("day2 buyer sell status = %+v", sv)
	}
	assertReconciles(t, ctx, w.svc, w.marketID)
	var journalNewDay int
	if err := w.svc.Pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.engine_journal WHERE market_id=$1 AND shard_id=0 AND event_type='NEW_DAY'`,
		uuidParam(w.marketID)).Scan(&journalNewDay); err != nil {
		t.Fatal(err)
	}
	if journalNewDay != 1 {
		t.Fatalf("NEW_DAY journal entries = %d want 1", journalNewDay)
	}
}

func TestAdvanceTradingDayPreconditionsAndLastDay(t *testing.T) {
	w := newS2AWorld(t, []string{"2026-12-24", "2026-12-25"}, nil)
	ctx := context.Background()
	// Day still open -> conflict.
	if _, err := w.svc.AdvanceTradingDay(ctx, w.marketID, 0, "too-early"); !errors.Is(err, ErrMarketState) {
		t.Fatalf("advance before close err = %v", err)
	}
	w.trade(t, 0, "d1", 1000, 100)
	w.closeDay(t, 0)
	if _, err := w.svc.SettleSeason(ctx, w.marketID, 1, "too-early-settle"); !errors.Is(err, ErrMarketState) {
		t.Fatalf("settle on non-final day err = %v", err)
	}
	w.advance(t, 1)
	if _, err := w.svc.SetMarketPhase(ctx, w.marketID, "continuous", 0, "day2-phase"); err != nil {
		t.Fatalf("SetMarketPhase day2: %v", err)
	}
	w.drain(t)
	w.closeDay(t, 1)
	var status string
	if err := w.svc.Pool.QueryRow(ctx, `SELECT status FROM market.markets WHERE id=$1`,
		uuidParam(w.marketID)).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "closed" {
		t.Fatalf("last day status = %s want closed", status)
	}
	if _, err := w.svc.AdvanceTradingDay(ctx, w.marketID, 0, "after-last"); !errors.Is(err, ErrMarketState) {
		t.Fatalf("advance after last day err = %v", err)
	}
}

func TestMetricsTurnoverWinRateSharpe(t *testing.T) {
	days := []string{"2026-12-24", "2026-12-25", "2026-12-28", "2026-12-29"}
	w := newS2AWorld(t, days, nil)
	ctx := context.Background()
	// Day 1: buyer buys 100 @ 1000.
	w.trade(t, 0, "d1", 1000, 100)
	w.closeDay(t, 0)
	// Day 2: buyer sells 100 @ 1050 back to seller (profitable close).
	w.advance(t, 1)
	if _, err := w.svc.SetMarketPhase(ctx, w.marketID, "continuous", 0, "d2-phase"); err != nil {
		t.Fatal(err)
	}
	w.drain(t)
	sell, err := w.svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.buyerID, ClientOrderID: "d2-buyer-sell",
		Symbol: w.symbol, Side: domain.SideSell, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1050, Qty: 100,
	})
	if err != nil || sell.Status != domain.StatusQueued {
		t.Fatalf("buyer sell = %+v err=%v", sell, err)
	}
	buy, err := w.svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.sellerID, ClientOrderID: "d2-seller-buy",
		Symbol: w.symbol, Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1050, Qty: 100,
	})
	if err != nil || buy.Status != domain.StatusQueued {
		t.Fatalf("seller buy = %+v err=%v", buy, err)
	}
	w.drain(t)
	sv, _ := w.svc.GetOrder(ctx, sell.ID)
	if sv.Status != domain.StatusFilled {
		t.Fatalf("d2 sell not filled: %+v", sv)
	}
	w.closeDay(t, 1)
	for d := 2; d < len(days); d++ {
		w.advance(t, d)
		if _, err := w.svc.SetMarketPhase(ctx, w.marketID, "continuous", 0, "phase-"+days[d]); err != nil {
			t.Fatal(err)
		}
		w.drain(t)
		w.closeDay(t, d)
	}
	// Final daily snapshot metrics for the buyer.
	var turnover, fees int64
	var winRate, sharpe, drawdown string
	if err := w.svc.Pool.QueryRow(ctx, `
		SELECT turnover, fees_paid, COALESCE(win_rate::text, ''), COALESCE(sharpe::text, ''), COALESCE(drawdown_pct::text, '')
		FROM market.account_equity_daily WHERE market_id=$1 AND account_id=$2 AND trade_date=$3`,
		uuidParam(w.marketID), uuidParam(w.buyerID), pgDateParam(days[len(days)-1])).Scan(
		&turnover, &fees, &winRate, &sharpe, &drawdown); err != nil {
		t.Fatal(err)
	}
	if turnover != 100*1000+100*1050 {
		t.Fatalf("turnover = %d want %d", turnover, 205_000)
	}
	if fees <= 0 {
		t.Fatalf("fees_paid = %d", fees)
	}
	if winRate == "" || winRate[:1] != "1" {
		t.Fatalf("buyer win_rate = %q", winRate)
	}
	if sharpe == "" || drawdown == "" {
		t.Fatalf("sharpe=%q drawdown=%q", sharpe, drawdown)
	}
	assertReconciles(t, ctx, w.svc, w.marketID)
}

func TestSettleSeasonReportSnapshotIdempotencyAndArchive(t *testing.T) {
	w := newS2AWorld(t, []string{"2026-12-24", "2026-12-25"}, nil)
	ctx := context.Background()
	w.trade(t, 0, "d1", 1000, 100)
	w.closeDay(t, 0)
	w.advance(t, 1)
	if _, err := w.svc.SetMarketPhase(ctx, w.marketID, "continuous", 0, "d2-phase"); err != nil {
		t.Fatal(err)
	}
	w.drain(t)
	w.closeDay(t, 1)
	res, err := w.svc.SettleSeason(ctx, w.marketID, 1, "settle-1")
	if err != nil {
		t.Fatalf("SettleSeason: %v", err)
	}
	if res.Status != "settled" || res.Replayed || res.SettlementID == "" || res.ReportHash == "" ||
		res.LeaderboardSnapshotID == "" || res.ReconciliationRunID == "" {
		t.Fatalf("settle result = %+v", res)
	}
	report, err := w.svc.SettlementReport(ctx, w.marketID)
	if err != nil {
		t.Fatalf("SettlementReport: %v", err)
	}
	if report.SettlementID != res.SettlementID || report.ReportHash != res.ReportHash {
		t.Fatalf("report view mismatch: %+v", report)
	}
	canonical, err := canonicalJSON(report.Report)
	if err != nil {
		t.Fatalf("canonical report JSON: %v", err)
	}
	sum := sha256.Sum256(canonical)
	if hex.EncodeToString(sum[:]) != report.ReportHash {
		t.Fatalf("report hash mismatch: got %s computed %s", report.ReportHash, hex.EncodeToString(sum[:]))
	}
	var payload map[string]any
	if err := json.Unmarshal(report.Report, &payload); err != nil {
		t.Fatalf("report JSON: %v", err)
	}
	for _, key := range []string{"schema_version", "settlement_id", "market_id", "accounts", "leaderboards", "market", "reconciliation", "disclaimer"} {
		if _, ok := payload[key]; !ok {
			t.Fatalf("report missing key %q: %v", key, payload)
		}
	}
	accounts, _ := payload["accounts"].([]any)
	if len(accounts) != 2 {
		t.Fatalf("report accounts = %d want 2", len(accounts))
	}
	boards, _ := payload["leaderboards"].(map[string]any)
	for _, board := range []string{"total", "human", "ai"} {
		if _, ok := boards[board]; !ok {
			t.Fatalf("report missing board %q", board)
		}
	}
	// Second call returns the same settlement idempotently.
	again, err := w.svc.SettleSeason(ctx, w.marketID, 1, "settle-2")
	if err != nil || !again.Replayed || again.SettlementID != res.SettlementID {
		t.Fatalf("settle replay = %+v err=%v", again, err)
	}
	// Leaderboard reads the immutable snapshot after settle.
	board, err := w.svc.Leaderboard(ctx, w.marketID, "normalized_return")
	if err != nil {
		t.Fatalf("Leaderboard: %v", err)
	}
	if len(board.Items) != 2 {
		t.Fatalf("snapshot leaderboard items = %d", len(board.Items))
	}
	// Archive: settled -> archived, idempotent; adjustments rejected afterwards.
	arch, err := w.svc.ArchiveSeason(ctx, w.marketID, 1, "archive-1")
	if err != nil || arch.Status != "archived" || arch.Replayed {
		t.Fatalf("ArchiveSeason = %+v err=%v", arch, err)
	}
	arch2, err := w.svc.ArchiveSeason(ctx, w.marketID, 1, "archive-2")
	if err != nil || !arch2.Replayed || arch2.Status != "archived" {
		t.Fatalf("ArchiveSeason replay = %+v err=%v", arch2, err)
	}
	if _, err := w.svc.ApplyAdjustment(ctx, AdjustmentRequest{
		MarketID: w.marketID, TargetAccountID: w.buyerID, AssetType: "CNY", DeltaCents: 100,
		Reason: "too late", IdempotencyKey: "late-adj", ActorUserID: 1,
	}); !errors.Is(err, ErrMarketState) {
		t.Fatalf("adjustment after archive err = %v", err)
	}
	seasons, err := w.svc.UserSeasons(ctx, w.buyerUser)
	if err != nil || len(seasons) != 1 || seasons[0].SettlementID == nil || *seasons[0].SettlementID != res.SettlementID {
		t.Fatalf("UserSeasons = %+v err=%v", seasons, err)
	}
	var auditCount int
	if err := w.svc.Pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.admin_audit WHERE market_id=$1 AND action='SEASON_SETTLED'`,
		uuidParam(w.marketID)).Scan(&auditCount); err != nil {
		t.Fatal(err)
	}
	if auditCount != 1 {
		t.Fatalf("SEASON_SETTLED audits = %d", auditCount)
	}
}

func TestSettleSeasonFailureLeavesMarketUnsettled(t *testing.T) {
	w := newS2AWorld(t, []string{"2026-12-24", "2026-12-25"}, nil)
	ctx := context.Background()
	w.trade(t, 0, "d1", 1000, 100)
	w.closeDay(t, 0)
	w.advance(t, 1)
	if _, err := w.svc.SetMarketPhase(ctx, w.marketID, "continuous", 0, "d2-phase"); err != nil {
		t.Fatal(err)
	}
	w.drain(t)
	w.closeDay(t, 1)
	// Inject a projection inconsistency that season_close reconciliation must catch.
	if _, err := w.svc.Pool.Exec(ctx, `
		UPDATE market.positions SET total_qty=total_qty+1, available_qty=available_qty+1
		WHERE account_id=$1 AND symbol=$2`, uuidParam(w.buyerID), w.symbol); err != nil {
		t.Fatal(err)
	}
	_, err := w.svc.SettleSeason(ctx, w.marketID, 1, "settle-bad")
	var failed *SettlementFailedError
	if !errors.As(err, &failed) || !errors.Is(err, ErrSeasonSettlementFailed) {
		t.Fatalf("settle with broken projection err = %v", err)
	}
	if failed.RunID == "" || failed.Breaks == 0 {
		t.Fatalf("settlement failure detail = %+v", failed)
	}
	var status string
	var settlementID *string
	if err := w.svc.Pool.QueryRow(ctx, `SELECT status, settlement_id::text FROM market.markets WHERE id=$1`,
		uuidParam(w.marketID)).Scan(&status, &settlementID); err != nil {
		t.Fatal(err)
	}
	if status != "closed" || settlementID != nil {
		t.Fatalf("market after failed settle status=%s settlement_id=%v", status, settlementID)
	}
	var failAudits int
	if err := w.svc.Pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.admin_audit WHERE market_id=$1 AND action='SEASON_SETTLEMENT_FAILED'`,
		uuidParam(w.marketID)).Scan(&failAudits); err != nil {
		t.Fatal(err)
	}
	if failAudits != 1 {
		t.Fatalf("SEASON_SETTLEMENT_FAILED audits = %d", failAudits)
	}
	// Repair the projection and settle again.
	if _, err := w.svc.Pool.Exec(ctx, `
		UPDATE market.positions SET total_qty=total_qty-1, available_qty=available_qty-1
		WHERE account_id=$1 AND symbol=$2`, uuidParam(w.buyerID), w.symbol); err != nil {
		t.Fatal(err)
	}
	ok, err := w.svc.SettleSeason(ctx, w.marketID, 1, "settle-fixed")
	if err != nil || ok.Status != "settled" || ok.Replayed {
		t.Fatalf("settle after repair = %+v err=%v", ok, err)
	}
}

func TestMultiMarketSameShardIsolation(t *testing.T) {
	pool := newTestDB(t)
	ctx := context.Background()
	svc := NewService(pool)
	create := func(name string) string {
		mkt, err := svc.CreateSeason(ctx, CreateSeasonRequest{
			Name: name, SeasonNo: 1, StartDate: "2026-12-24", EndDate: "2026-12-25",
			TradingDays: []string{"2026-12-24", "2026-12-25"},
			Symbols: []SeasonSymbolRequest{{
				Symbol: "600519", ShardID: 0, PrevCloseCents: 1000,
				IssuedShares: 1_000_000, FloatShares: 1_000_000,
			}},
		})
		if err != nil {
			t.Fatalf("CreateSeason %s: %v", name, err)
		}
		if _, err := svc.OpenMarket(ctx, mkt.ID, "continuous", 0, "open-"+name); err != nil {
			t.Fatalf("OpenMarket %s: %v", name, err)
		}
		return mkt.ID
	}
	marketA := create("season-a")
	marketB := create("season-b")
	if marketA == marketB {
		t.Fatal("market ids must differ")
	}
	hostA := startHost(t, svc, marketA, "leader-a", 2)
	hostB := startHost(t, svc, marketB, "leader-b", 2)
	settler := NewSettler(pool)
	drainPipeline(t, ctx, hostA, settler)
	drainPipeline(t, ctx, hostB, settler)
	var leaseRows int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.shard_leases WHERE shard_id=0`).Scan(&leaseRows); err != nil {
		t.Fatal(err)
	}
	if leaseRows != 2 {
		t.Fatalf("shard_leases rows = %d want 2", leaseRows)
	}
	// Trade in market A only; market B journal remains at its phase command.
	userA := insertTestUser(t, ctx, svc, "multi-a@example.com")
	userB := insertTestUser(t, ctx, svc, "multi-b@example.com")
	joinA, _, err := svc.JoinSeason(ctx, marketA, userA, "j-a")
	if err != nil {
		t.Fatal(err)
	}
	joinB, _, err := svc.JoinSeason(ctx, marketB, userB, "j-b")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.IssueInitialShares(ctx, IssueInitialSharesRequest{
		MarketID: marketB, AccountID: joinB.AccountID, Symbol: "600519", Qty: 100,
		BuyDate: "2026-12-24", SellableDate: "2026-12-24",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: marketB, AccountID: joinB.AccountID, ClientOrderID: "multi-b-sell",
		Symbol: "600519", Side: domain.SideSell, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1000, Qty: 100,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: marketB, AccountID: joinB.AccountID, ClientOrderID: "multi-b-buy",
		Symbol: "600519", Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1000, Qty: 100,
	}); err != nil {
		t.Fatal(err)
	}
	_ = joinA
	// Same-account crossing is prevented by cancel_passive; both markets still
	// stay independently reconcilable.
	drainPipeline(t, ctx, hostA, settler)
	drainPipeline(t, ctx, hostB, settler)
	assertReconciles(t, ctx, svc, marketA)
	assertReconciles(t, ctx, svc, marketB)
	// Engine hosts can independently process NEW_DAY after closing both days.
	for _, tc := range []struct {
		id   string
		host *EngineHost
	}{{marketA, hostA}, {marketB, hostB}} {
		if _, err := svc.CloseMarketDay(ctx, tc.id, 0, "close-"+tc.id, func(c context.Context, _ string) error {
			for {
				n, err := tc.host.ProcessAll(c, 0)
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
		}); err != nil {
			t.Fatalf("close %s: %v", tc.id, err)
		}
	}
	assertReconciles(t, ctx, svc, marketA)
	assertReconciles(t, ctx, svc, marketB)
	// Both markets advance to the next day with the same shard_id=0.
	for _, tc := range []struct {
		id   string
		host *EngineHost
	}{{marketA, hostA}, {marketB, hostB}} {
		if _, err := svc.AdvanceTradingDay(ctx, tc.id, 0, "next-"+tc.id); err != nil {
			t.Fatalf("advance %s: %v", tc.id, err)
		}
		for {
			n, err := tc.host.ProcessAll(ctx, 0)
			if err != nil {
				t.Fatalf("process NEW_DAY %s: %v", tc.id, err)
			}
			s, err := settler.ProcessAll(ctx)
			if err != nil {
				t.Fatalf("settle %s: %v", tc.id, err)
			}
			if n == 0 && s == 0 {
				break
			}
		}
		var td string
		if err := pool.QueryRow(ctx, `SELECT trade_date::text FROM market.markets WHERE id=$1`, uuidParam(tc.id)).Scan(&td); err != nil {
			t.Fatal(err)
		}
		if td != "2026-12-25" {
			t.Fatalf("market %s trade_date = %s", tc.id, td)
		}
	}
	assertReconciles(t, ctx, svc, marketA)
	assertReconciles(t, ctx, svc, marketB)
	var journalA, journalB, newDaysA, newDaysB int64
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.engine_journal WHERE market_id=$1 AND shard_id=0`,
		uuidParam(marketA)).Scan(&journalA); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.engine_journal WHERE market_id=$1 AND shard_id=0`,
		uuidParam(marketB)).Scan(&journalB); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.engine_journal WHERE market_id=$1 AND shard_id=0 AND event_type='NEW_DAY'`,
		uuidParam(marketA)).Scan(&newDaysA); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.engine_journal WHERE market_id=$1 AND shard_id=0 AND event_type='NEW_DAY'`,
		uuidParam(marketB)).Scan(&newDaysB); err != nil {
		t.Fatal(err)
	}
	if journalA < 1 || journalB < 1 || newDaysA != 1 || newDaysB != 1 {
		t.Fatalf("journal counts A=%d B=%d newDayA=%d newDayB=%d", journalA, journalB, newDaysA, newDaysB)
	}
}

func TestTradingClockStepsThroughPhasesAndNextDay(t *testing.T) {
	days := []string{"2026-12-24", "2026-12-25"}
	rules := map[string]any{"clock": map[string]any{
		"enabled": true, "pre_open_ms": 1000, "opening_auction_ms": 1000,
		"continuous_ms": 1000, "closing_auction_ms": 1000, "auto_next_day": true,
	}}
	pool := newTestDB(t)
	ctx := context.Background()
	svc := NewService(pool)
	mkt, err := svc.CreateSeason(ctx, CreateSeasonRequest{
		Name: "clock", SeasonNo: 1, StartDate: days[0], EndDate: days[1], TradingDays: days, Rules: rules,
		Symbols: []SeasonSymbolRequest{{
			Symbol: "600519", ShardID: 0, PrevCloseCents: 1000,
			IssuedShares: 1_000_000, FloatShares: 1_000_000,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.OpenMarket(ctx, mkt.ID, "pre_open", 0, "open"); err != nil {
		t.Fatal(err)
	}
	host := startHost(t, svc, mkt.ID, "clock-leader", 2)
	settler := NewSettler(pool)
	drain := func() {
		for {
			n, err := host.ProcessAll(ctx, 0)
			if err != nil {
				t.Fatalf("ProcessAll: %v", err)
			}
			s, err := settler.ProcessAll(ctx)
			if err != nil {
				t.Fatalf("ProcessAll settler: %v", err)
			}
			if n == 0 && s == 0 {
				return
			}
		}
	}
	backdate := func() {
		if _, err := pool.Exec(ctx, `UPDATE market.markets SET phase_started_at=now() - interval '5 seconds' WHERE id=$1`,
			uuidParam(mkt.ID)); err != nil {
			t.Fatal(err)
		}
	}
	phaseOf := func() string {
		var p string
		if err := pool.QueryRow(ctx, `SELECT phase FROM market.markets WHERE id=$1`, uuidParam(mkt.ID)).Scan(&p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	// Not enough elapsed time: no transition.
	stepped, err := svc.StepTradingClock(ctx, mkt.ID, "test")
	if err != nil || stepped {
		t.Fatalf("clock before deadline stepped=%v err=%v", stepped, err)
	}
	for _, want := range []string{"opening_auction", "continuous", "closing_auction", "closed"} {
		backdate()
		stepped, err = svc.StepTradingClock(ctx, mkt.ID, "test")
		if err != nil || !stepped {
			t.Fatalf("clock step to %s: stepped=%v err=%v", want, stepped, err)
		}
		if got := phaseOf(); got != want {
			t.Fatalf("clock phase = %s want %s", got, want)
		}
		drain()
		if want == "closed" {
			if _, _, err := svc.FinalizeCloseDayIfReady(ctx, mkt.ID, "clock-test"); err != nil {
				t.Fatalf("finalize day1: %v", err)
			}
		}
	}
	// After day 1 is finalized, auto_next_day rolls to day 2 pre_open.
	stepped, err = svc.StepTradingClock(ctx, mkt.ID, "test")
	if err != nil || !stepped {
		t.Fatalf("clock next day stepped=%v err=%v", stepped, err)
	}
	var tradeDate string
	if err := pool.QueryRow(ctx, `SELECT trade_date::text FROM market.markets WHERE id=$1`, uuidParam(mkt.ID)).Scan(&tradeDate); err != nil {
		t.Fatal(err)
	}
	if tradeDate != days[1] || phaseOf() != "pre_open" {
		t.Fatalf("after auto next day: trade_date=%s phase=%s", tradeDate, phaseOf())
	}
	drain()
	// Advance through day 2 to closed (last day: finalize sets status closed).
	for _, want := range []string{"opening_auction", "continuous", "closing_auction", "closed"} {
		backdate()
		stepped, err = svc.StepTradingClock(ctx, mkt.ID, "test")
		if err != nil || !stepped {
			t.Fatalf("day2 clock step to %s: stepped=%v err=%v", want, stepped, err)
		}
		if got := phaseOf(); got != want {
			t.Fatalf("day2 clock phase = %s want %s", got, want)
		}
		drain()
		if want == "closed" {
			if _, _, err := svc.FinalizeCloseDayIfReady(ctx, mkt.ID, "clock-test"); err != nil {
				t.Fatalf("finalize day2: %v", err)
			}
		}
	}
	// Last day stays closed; clock does not create a third day.
	backdate()
	stepped, err = svc.StepTradingClock(ctx, mkt.ID, "test")
	if err != nil || stepped {
		t.Fatalf("clock after last day stepped=%v err=%v", stepped, err)
	}
}
