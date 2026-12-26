package marketpg

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"quantsage/market/internal/domain"
	"quantsage/market/internal/engine"
)

// ErrSeasonSettlementFailed marks a season settlement whose full reconciliation failed.
var ErrSeasonSettlementFailed = errors.New("season settlement failed")

// SettlementFailedError carries the reconciliation run id and break count for
// a failed season settlement (API detail + audit).
type SettlementFailedError struct {
	RunID  string
	Breaks int
	Checks map[string]int
}

func (e *SettlementFailedError) Error() string {
	return fmt.Sprintf("season settlement reconciliation failed: run=%s breaks=%d", e.RunID, e.Breaks)
}

func (e *SettlementFailedError) Unwrap() error { return ErrSeasonSettlementFailed }

// NextDayResult is the admin response for AdvanceTradingDay.
type NextDayResult struct {
	MarketID          string `json:"market_id"`
	Status            string `json:"status"`
	Phase             string `json:"phase"`
	PhaseSeq          int64  `json:"phase_seq"`
	TradeDate         string `json:"trade_date"`
	PreviousTradeDate string `json:"previous_trade_date"`
	Replayed          bool   `json:"replayed,omitempty"`
	UnlockedLots      int    `json:"unlocked_lots"`
	UnlockedShares    int64  `json:"unlocked_shares"`
	Shards            int    `json:"shards"`
}

// SettleResult is the admin response for SettleSeason.
type SettleResult struct {
	SettlementID          string `json:"settlement_id"`
	MarketID              string `json:"market_id"`
	Status                string `json:"status"`
	SettledAt             string `json:"settled_at"`
	ReportHash            string `json:"report_hash"`
	LeaderboardSnapshotID string `json:"leaderboard_snapshot_id"`
	ReconciliationRunID   string `json:"reconciliation_run_id"`
	Replayed              bool   `json:"replayed,omitempty"`
}

// ArchiveResult is the admin response for ArchiveSeason.
type ArchiveResult struct {
	MarketID   string `json:"market_id"`
	Status     string `json:"status"`
	ArchivedAt string `json:"archived_at"`
	Replayed   bool   `json:"replayed,omitempty"`
}

// AdvanceTradingDay rolls a closed trading day into the next scheduled trading
// day: next-day prev_close / limit bands, T+1 unlock ledger transactions, and
// one NEW_DAY engine command per shard, all in one transaction.
func (s *Service) AdvanceTradingDay(ctx context.Context, marketID string, actorUserID int64, requestID string) (NextDayResult, error) {
	if _, err := UUIDString(marketID); err != nil {
		return NextDayResult{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	tx, err := beginTx(ctx, s.Pool)
	if err != nil {
		return NextDayResult{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var status, phase, tradeDate string
	var phaseSeq int64
	if err := tx.QueryRow(ctx, `
		SELECT status, phase, phase_seq, trade_date::text FROM market.markets WHERE id=$1 FOR UPDATE`,
		uuidParam(marketID)).Scan(&status, &phase, &phaseSeq, &tradeDate); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return NextDayResult{}, fmt.Errorf("%w: market %s", ErrNotFound, marketID)
		}
		return NextDayResult{}, err
	}
	var dayStatus string
	if err := tx.QueryRow(ctx, `
		SELECT status FROM market.trading_days WHERE market_id=$1 AND trade_date=$2 FOR UPDATE`,
		uuidParam(marketID), pgDateParam(tradeDate)).Scan(&dayStatus); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return NextDayResult{}, fmt.Errorf("%w: trading day %s missing", ErrMarketState, tradeDate)
		}
		return NextDayResult{}, err
	}
	if dayStatus == "open" || dayStatus == "scheduled" {
		// Idempotent replay: this day was created by a previous advance.
		var prevDate string
		err := tx.QueryRow(ctx, `
			SELECT COALESCE(payload->>'previous_trade_date', '')
			FROM market.admin_audit
			WHERE market_id=$1 AND action='TRADING_DAY_STARTED' AND payload->>'trade_date'=$2
			ORDER BY id DESC LIMIT 1`, uuidParam(marketID), tradeDate).Scan(&prevDate)
		if err == nil {
			return NextDayResult{
				MarketID: marketID, Status: status, Phase: phase, PhaseSeq: phaseSeq,
				TradeDate: tradeDate, PreviousTradeDate: prevDate, Replayed: true,
			}, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return NextDayResult{}, err
		}
		return NextDayResult{}, fmt.Errorf("%w: current trading day %s is not closed", ErrMarketState, tradeDate)
	}
	if dayStatus != "closed" && dayStatus != "settled" {
		return NextDayResult{}, fmt.Errorf("%w: current trading day %s status %s cannot advance", ErrMarketState, tradeDate, dayStatus)
	}
	if status != "trading" {
		return NextDayResult{}, fmt.Errorf("%w: market status %s cannot advance", ErrMarketState, status)
	}
	var pendingCmd, pendingTask, activeOrders, heldRes int64
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.engine_commands WHERE market_id=$1 AND status='pending'`,
		uuidParam(marketID)).Scan(&pendingCmd); err != nil {
		return NextDayResult{}, err
	}
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.settlement_tasks WHERE market_id=$1 AND status='pending'`,
		uuidParam(marketID)).Scan(&pendingTask); err != nil {
		return NextDayResult{}, err
	}
	if pendingCmd > 0 || pendingTask > 0 {
		return NextDayResult{}, fmt.Errorf("%w: pending_commands=%d pending_tasks=%d", ErrClosePending, pendingCmd, pendingTask)
	}
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.orders
		WHERE market_id=$1 AND status NOT IN ('FILLED','CANCELLED','EXPIRED','REJECTED')`,
		uuidParam(marketID)).Scan(&activeOrders); err != nil {
		return NextDayResult{}, err
	}
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.reservations WHERE market_id=$1 AND status='held'`,
		uuidParam(marketID)).Scan(&heldRes); err != nil {
		return NextDayResult{}, err
	}
	if activeOrders > 0 || heldRes > 0 {
		return NextDayResult{}, fmt.Errorf("%w: open orders=%d held reservations=%d", ErrMarketState, activeOrders, heldRes)
	}
	var recStatus string
	if err := tx.QueryRow(ctx, `
		SELECT status FROM market.reconciliation_runs
		WHERE market_id=$1 AND trade_date=$2 AND scope='daily'
		ORDER BY started_at DESC LIMIT 1`, uuidParam(marketID), pgDateParam(tradeDate)).Scan(&recStatus); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return NextDayResult{}, fmt.Errorf("%w: daily reconciliation for %s missing", ErrMarketState, tradeDate)
		}
		return NextDayResult{}, err
	}
	if recStatus != "passed" {
		return NextDayResult{}, fmt.Errorf("%w: daily reconciliation for %s not passed", ErrMarketState, tradeDate)
	}
	var nextDate string
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(MIN(trade_date)::text, '') FROM market.trading_days
		WHERE market_id=$1 AND trade_date > $2 AND status='scheduled'`,
		uuidParam(marketID), pgDateParam(tradeDate)).Scan(&nextDate); err != nil {
		return NextDayResult{}, err
	}
	if nextDate == "" {
		return NextDayResult{}, fmt.Errorf("%w: no next scheduled trading day (season end)", ErrMarketState)
	}
	var nextStatus string
	if err := tx.QueryRow(ctx, `
		SELECT status FROM market.trading_days WHERE market_id=$1 AND trade_date=$2 FOR UPDATE`,
		uuidParam(marketID), pgDateParam(nextDate)).Scan(&nextStatus); err != nil {
		return NextDayResult{}, err
	}
	if nextStatus != "scheduled" {
		return NextDayResult{}, fmt.Errorf("%w: next trading day %s status %s", ErrMarketState, nextDate, nextStatus)
	}

	type symbolRow struct {
		symbol    string
		shardID   int
		status    string
		isST      bool
		prevClose pgtype.Int8
		lastPrice pgtype.Int8
		dayClose  pgtype.Int8
		dayPrev   pgtype.Int8
	}
	rows, err := tx.Query(ctx, `
		SELECT ms.symbol, ms.shard_id, ms.status, ms.is_st, ms.prev_close, ms.last_price,
		       sd.close, sd.prev_close
		FROM market.market_symbols ms
		LEFT JOIN market.symbol_days sd
		  ON sd.market_id=ms.market_id AND sd.symbol=ms.symbol AND sd.trade_date=$2
		WHERE ms.market_id=$1 ORDER BY ms.symbol`, uuidParam(marketID), pgDateParam(tradeDate))
	if err != nil {
		return NextDayResult{}, err
	}
	var symbols []symbolRow
	for rows.Next() {
		var sr symbolRow
		if err := rows.Scan(&sr.symbol, &sr.shardID, &sr.status, &sr.isST,
			&sr.prevClose, &sr.lastPrice, &sr.dayClose, &sr.dayPrev); err != nil {
			rows.Close()
			return NextDayResult{}, err
		}
		symbols = append(symbols, sr)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return NextDayResult{}, err
	}
	if len(symbols) == 0 {
		return NextDayResult{}, fmt.Errorf("%w: market has no symbols", ErrMarketState)
	}
	shardSymbols := map[int][]engine.SymbolConfig{}
	var shardIDs []int
	seenShard := map[int]bool{}
	for _, sr := range symbols {
		prev := int64(0)
		switch {
		case sr.dayClose.Valid && sr.dayClose.Int64 > 0:
			prev = sr.dayClose.Int64
		case sr.lastPrice.Valid && sr.lastPrice.Int64 > 0:
			prev = sr.lastPrice.Int64
		case sr.dayPrev.Valid && sr.dayPrev.Int64 > 0:
			prev = sr.dayPrev.Int64
		case sr.prevClose.Valid:
			prev = sr.prevClose.Int64
		}
		band, err := domain.LimitBandFor(sr.symbol, sr.isST, prev)
		if err != nil {
			return NextDayResult{}, fmt.Errorf("%w: next-day band for %s: %v", ErrMarketState, sr.symbol, err)
		}
		dayStatusNext := "active"
		halted := sr.status == "halted"
		if halted {
			dayStatusNext = "halted"
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO market.symbol_days (market_id, symbol, trade_date, prev_close, limit_up, limit_down, status)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			uuidParam(marketID), sr.symbol, pgDateParam(nextDate), prev, band.UpCents, band.DownCents, dayStatusNext); err != nil {
			return NextDayResult{}, err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE market.market_symbols SET prev_close=$3 WHERE market_id=$1 AND symbol=$2`,
			uuidParam(marketID), sr.symbol, prev); err != nil {
			return NextDayResult{}, err
		}
		if !seenShard[sr.shardID] {
			seenShard[sr.shardID] = true
			shardIDs = append(shardIDs, sr.shardID)
		}
		shardSymbols[sr.shardID] = append(shardSymbols[sr.shardID], engine.SymbolConfig{
			Symbol: sr.symbol, PrevCloseCents: prev, LimitUpCents: band.UpCents,
			LimitDownCents: band.DownCents, Halted: halted,
		})
	}
	sort.Ints(shardIDs)

	unlockedLots, unlockedShares, err := s.unlockT1Tx(ctx, tx, marketID, nextDate)
	if err != nil {
		return NextDayResult{}, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE market.markets
		SET trade_date=$2, phase='pre_open', phase_seq=phase_seq+1,
		    phase_started_at=now(), updated_at=now()
		WHERE id=$1`, uuidParam(marketID), pgDateParam(nextDate)); err != nil {
		return NextDayResult{}, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE market.trading_days SET status='open', opened_at=now(), phase='pre_open'
		WHERE market_id=$1 AND trade_date=$2`, uuidParam(marketID), pgDateParam(nextDate)); err != nil {
		return NextDayResult{}, err
	}
	if _, err := s.applyAIPopulationAtBoundaryTx(ctx, tx, marketID, nextDate, actorUserID, requestID); err != nil {
		return NextDayResult{}, err
	}
	for _, shard := range shardIDs {
		if err := enqueueEngineCommandTx(ctx, tx, marketID, shard, engine.Command{
			Type: engine.CommandNewDay, TradeDate: domain.Date(nextDate), Symbols: shardSymbols[shard],
		}); err != nil {
			return NextDayResult{}, err
		}
	}
	var actorPtr *int64
	if actorUserID != 0 {
		actorPtr = &actorUserID
	}
	triggeredBy := "controller"
	if actorUserID != 0 {
		triggeredBy = "user"
	}
	if err := insertAudit(ctx, tx, marketID, actorPtr, "TRADING_DAY_STARTED", "market", marketID, requestID, "", map[string]any{
		"trade_date": nextDate, "previous_trade_date": tradeDate, "unlocked_lots": unlockedLots,
		"unlocked_shares": unlockedShares, "shards": len(shardIDs), "triggered_by": triggeredBy,
	}); err != nil {
		return NextDayResult{}, err
	}
	if err := emitOutboxTx(ctx, tx, marketID, OutboxTopicMarket, "", ""); err != nil {
		return NextDayResult{}, err
	}
	var newPhaseSeq int64
	var newPhase, newStatus string
	if err := tx.QueryRow(ctx, `
		SELECT status, phase, phase_seq FROM market.markets WHERE id=$1`, uuidParam(marketID)).Scan(
		&newStatus, &newPhase, &newPhaseSeq); err != nil {
		return NextDayResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return NextDayResult{}, err
	}
	return NextDayResult{
		MarketID: marketID, Status: newStatus, Phase: newPhase, PhaseSeq: newPhaseSeq,
		TradeDate: nextDate, PreviousTradeDate: tradeDate,
		UnlockedLots: unlockedLots, UnlockedShares: unlockedShares, Shards: len(shardIDs),
	}, nil
}

// unlockT1Tx posts T+1 unlocks for all lots whose sellable_date has arrived.
func (s *Service) unlockT1Tx(ctx context.Context, tx pgx.Tx, marketID, nextDate string) (int, int64, error) {
	rows, err := tx.Query(ctx, `
		SELECT id::text, account_id::text, symbol, remaining_qty, unlocked_qty
		FROM market.position_lots
		WHERE market_id=$1 AND sellable_date <= $2 AND remaining_qty > unlocked_qty
		ORDER BY account_id, symbol, buy_date, lot_seq
		FOR UPDATE`, uuidParam(marketID), pgDateParam(nextDate))
	if err != nil {
		return 0, 0, err
	}
	type lotUnlock struct {
		id, accountID, symbol string
		remaining, unlocked   int64
	}
	var lots []lotUnlock
	for rows.Next() {
		var l lotUnlock
		if err := rows.Scan(&l.id, &l.accountID, &l.symbol, &l.remaining, &l.unlocked); err != nil {
			rows.Close()
			return 0, 0, err
		}
		lots = append(lots, l)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, 0, err
	}
	unlockedLots := 0
	var unlockedShares int64
	for _, l := range lots {
		delta := l.remaining - l.unlocked
		if delta <= 0 {
			continue
		}
		if _, err := tx.Exec(ctx, `
			UPDATE market.position_lots SET unlocked_qty = unlocked_qty + $2 WHERE id=$1`,
			uuidParam(l.id), delta); err != nil {
			return 0, 0, err
		}
		tag, err := tx.Exec(ctx, `
			UPDATE market.positions
			SET locked_qty = locked_qty - $3, available_qty = available_qty + $3,
			    version = version + 1, updated_at = now()
			WHERE account_id=$1 AND symbol=$2 AND locked_qty >= $3`,
			uuidParam(l.accountID), l.symbol, delta)
		if err != nil {
			return 0, 0, err
		}
		if tag.RowsAffected() != 1 {
			return 0, 0, fmt.Errorf("unlock lot %s: position locked_qty insufficient", l.id)
		}
		stockID := participantStockLedgerID(marketID, l.accountID, l.symbol)
		accounts, err := lockLedgerAccounts(ctx, tx, []string{stockID})
		if err != nil {
			return 0, 0, err
		}
		if err := postLedgerTx(ctx, tx, accounts, ledgerTxInput{
			ID: DeterministicUUID("market:"+marketID+":unlock", l.id), MarketID: marketID,
			Type: domain.TxUnlockT1, RefType: "position_lot", RefID: l.id,
			IdempotencyKey: "unlock:" + l.id,
			Entries: []ledgerEntryInput{
				{LedgerAccountID: stockID, Bucket: domain.BucketLocked, Delta: -delta},
				{LedgerAccountID: stockID, Bucket: domain.BucketAvailable, Delta: delta},
			},
		}); err != nil {
			return 0, 0, err
		}
		unlockedLots++
		unlockedShares += delta
	}
	return unlockedLots, unlockedShares, nil
}

func (s *Service) settlementResultTx(ctx context.Context, q rowQuerier, marketID string) (SettleResult, error) {
	var res SettleResult
	var settledAt time.Time
	var snapshotID, reconID pgtype.Text
	if err := q.QueryRow(ctx, `
		SELECT ss.id::text, ss.market_id::text, m.status, ss.settled_at, ss.report_hash,
		       ss.leaderboard_snapshot_id::text, ss.reconciliation_run_id::text
		FROM market.season_settlements ss
		JOIN market.markets m ON m.id = ss.market_id
		WHERE ss.market_id=$1`, uuidParam(marketID)).Scan(
		&res.SettlementID, &res.MarketID, &res.Status, &settledAt, &res.ReportHash,
		&snapshotID, &reconID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return SettleResult{}, fmt.Errorf("%w: settlement for market %s", ErrNotFound, marketID)
		}
		return SettleResult{}, err
	}
	res.SettledAt = formatTS(settledAt)
	res.LeaderboardSnapshotID = snapshotID.String
	res.ReconciliationRunID = reconID.String
	res.Replayed = true
	return res, nil
}

// SettleSeason freezes a closed season: full season_close reconciliation,
// immutable settlement report + leaderboard snapshot + report hash, idempotent.
func (s *Service) SettleSeason(ctx context.Context, marketID string, actorUserID int64, requestID string) (SettleResult, error) {
	if _, err := UUIDString(marketID); err != nil {
		return SettleResult{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	var status string
	if err := s.Pool.QueryRow(ctx, `SELECT status FROM market.markets WHERE id=$1`,
		uuidParam(marketID)).Scan(&status); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return SettleResult{}, fmt.Errorf("%w: market %s", ErrNotFound, marketID)
		}
		return SettleResult{}, err
	}
	if status == "settled" || status == "archived" {
		return s.settlementResultTx(ctx, s.Pool, marketID)
	}
	if status != "closed" && status != "closing_freezing" {
		return SettleResult{}, fmt.Errorf("%w: market status %s cannot settle", ErrMarketState, status)
	}
	var lastDate, dayStatus, phase string
	if err := s.Pool.QueryRow(ctx, `
		SELECT COALESCE(MAX(trade_date)::text, '') FROM market.trading_days WHERE market_id=$1`,
		uuidParam(marketID)).Scan(&lastDate); err != nil {
		return SettleResult{}, err
	}
	if lastDate == "" {
		return SettleResult{}, fmt.Errorf("%w: market has no trading days", ErrMarketState)
	}
	if err := s.Pool.QueryRow(ctx, `
		SELECT status FROM market.trading_days WHERE market_id=$1 AND trade_date=$2`,
		uuidParam(marketID), pgDateParam(lastDate)).Scan(&dayStatus); err != nil {
		return SettleResult{}, err
	}
	if err := s.Pool.QueryRow(ctx, `SELECT phase FROM market.markets WHERE id=$1`,
		uuidParam(marketID)).Scan(&phase); err != nil {
		return SettleResult{}, err
	}
	if dayStatus != "closed" && dayStatus != "settled" {
		return SettleResult{}, fmt.Errorf("%w: final trading day %s is not closed", ErrMarketState, lastDate)
	}
	if phase != "closed" {
		return SettleResult{}, fmt.Errorf("%w: market phase %s is not closed", ErrMarketState, phase)
	}
	var pendingCmd, pendingTask int64
	if err := s.Pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.engine_commands WHERE market_id=$1 AND status='pending'`,
		uuidParam(marketID)).Scan(&pendingCmd); err != nil {
		return SettleResult{}, err
	}
	if err := s.Pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.settlement_tasks WHERE market_id=$1 AND status='pending'`,
		uuidParam(marketID)).Scan(&pendingTask); err != nil {
		return SettleResult{}, err
	}
	if pendingCmd > 0 || pendingTask > 0 {
		return SettleResult{}, fmt.Errorf("%w: pending_commands=%d pending_tasks=%d", ErrClosePending, pendingCmd, pendingTask)
	}
	triggeredBy := "settle"
	if actorUserID != 0 {
		triggeredBy = fmt.Sprintf("settle:%d", actorUserID)
	}
	rec, err := NewReconciler(s.Pool).Run(ctx, marketID, lastDate, "season_close", triggeredBy)
	if err != nil {
		return SettleResult{}, err
	}
	if !rec.Passed {
		actorPtr := actorPtrFor(actorUserID)
		if tx, txErr := beginTx(ctx, s.Pool); txErr == nil {
			_ = insertAudit(ctx, tx, marketID, actorPtr, "SEASON_SETTLEMENT_FAILED", "market", marketID, requestID, "",
				map[string]any{"run_id": rec.RunID, "breaks": len(rec.Breaks), "checks": rec.Checks})
			_ = tx.Commit(ctx)
		}
		return SettleResult{}, &SettlementFailedError{RunID: rec.RunID, Breaks: len(rec.Breaks), Checks: rec.Checks}
	}

	tx, err := beginTx(ctx, s.Pool)
	if err != nil {
		return SettleResult{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var curStatus string
	var curPhase string
	if err := tx.QueryRow(ctx, `SELECT status, phase FROM market.markets WHERE id=$1 FOR UPDATE`,
		uuidParam(marketID)).Scan(&curStatus, &curPhase); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return SettleResult{}, fmt.Errorf("%w: market %s", ErrNotFound, marketID)
		}
		return SettleResult{}, err
	}
	if curStatus == "settled" || curStatus == "archived" {
		_ = tx.Rollback(ctx)
		return s.settlementResultTx(ctx, s.Pool, marketID)
	}
	var existing string
	err = tx.QueryRow(ctx, `SELECT id::text FROM market.season_settlements WHERE market_id=$1`,
		uuidParam(marketID)).Scan(&existing)
	if err == nil {
		_ = tx.Rollback(ctx)
		return s.settlementResultTx(ctx, s.Pool, marketID)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return SettleResult{}, err
	}
	settlementID := NewUUID()
	snapshotID := NewUUID()
	settledAt := time.Now().UTC().Truncate(time.Millisecond)
	report, err := s.buildSeasonSettlementReportTx(ctx, tx, marketID, settlementID, lastDate, settledAt, rec)
	if err != nil {
		return SettleResult{}, err
	}
	reportBytes, err := json.Marshal(report)
	if err != nil {
		return SettleResult{}, err
	}
	canonical, err := canonicalJSON(reportBytes)
	if err != nil {
		return SettleResult{}, err
	}
	sum := sha256.Sum256(canonical)
	reportHash := hex.EncodeToString(sum[:])
	boardRows, err := json.Marshal(report.Leaderboards["total"])
	if err != nil {
		return SettleResult{}, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO market.leaderboard_snapshots (id, market_id, trade_date, scope, ranking_metric, rows, generated_at)
		VALUES ($1, $2, NULL, 'season_final', 'normalized_return', $3, $4)`,
		uuidParam(snapshotID), uuidParam(marketID), boardRows, settledAt); err != nil {
		return SettleResult{}, err
	}
	generatedBy := "settle"
	if actorUserID != 0 {
		generatedBy = fmt.Sprintf("user:%d", actorUserID)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO market.season_settlements (
			id, market_id, season_no, start_date, end_date, settled_at, report, report_hash,
			leaderboard_snapshot_id, reconciliation_run_id, generated_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		uuidParam(settlementID), uuidParam(marketID), report.SeasonNo, pgDateParam(report.StartDate),
		pgDateParam(report.EndDate), settledAt, reportBytes, reportHash,
		uuidParam(snapshotID), uuidParam(rec.RunID), generatedBy); err != nil {
		return SettleResult{}, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE market.markets
		SET status='settled', settlement_id=$2, settled_at=$3, updated_at=now()
		WHERE id=$1`, uuidParam(marketID), uuidParam(settlementID), settledAt); err != nil {
		return SettleResult{}, err
	}
	if err := insertAudit(ctx, tx, marketID, actorPtrFor(actorUserID), "SEASON_SETTLED", "market", marketID, requestID, "", map[string]any{
		"settlement_id": settlementID, "report_hash": reportHash,
		"leaderboard_snapshot_id": snapshotID, "reconciliation_run_id": rec.RunID,
	}); err != nil {
		return SettleResult{}, err
	}
	if err := emitOutboxTx(ctx, tx, marketID, OutboxTopicMarket, "", ""); err != nil {
		return SettleResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return SettleResult{}, err
	}
	return SettleResult{
		SettlementID: settlementID, MarketID: marketID, Status: "settled",
		SettledAt: formatTS(settledAt), ReportHash: reportHash,
		LeaderboardSnapshotID: snapshotID, ReconciliationRunID: rec.RunID,
	}, nil
}

// canonicalJSON returns a deterministic JSON encoding (object keys sorted,
// no extra whitespace) used for report_hash so the hash can be re-verified
// after JSONB round-tripping.
func canonicalJSON(raw []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return json.Marshal(v)
}

func actorPtrFor(actorUserID int64) *int64 {
	if actorUserID == 0 {
		return nil
	}
	return &actorUserID
}

// ArchiveSeason moves a settled season to archived (read-only history).
func (s *Service) ArchiveSeason(ctx context.Context, marketID string, actorUserID int64, requestID string) (ArchiveResult, error) {
	if _, err := UUIDString(marketID); err != nil {
		return ArchiveResult{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	tx, err := beginTx(ctx, s.Pool)
	if err != nil {
		return ArchiveResult{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var status string
	var archivedAt pgtype.Timestamptz
	if err := tx.QueryRow(ctx, `
		SELECT status, archived_at FROM market.markets WHERE id=$1 FOR UPDATE`,
		uuidParam(marketID)).Scan(&status, &archivedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ArchiveResult{}, fmt.Errorf("%w: market %s", ErrNotFound, marketID)
		}
		return ArchiveResult{}, err
	}
	if status == "archived" {
		res := ArchiveResult{MarketID: marketID, Status: status, Replayed: true}
		if archivedAt.Valid {
			res.ArchivedAt = formatTS(archivedAt.Time)
		}
		return res, nil
	}
	if status != "settled" {
		return ArchiveResult{}, fmt.Errorf("%w: market status %s cannot archive", ErrMarketState, status)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE market.markets SET status='archived', archived_at=now(), updated_at=now() WHERE id=$1`,
		uuidParam(marketID)); err != nil {
		return ArchiveResult{}, err
	}
	if err := insertAudit(ctx, tx, marketID, actorPtrFor(actorUserID), "SEASON_ARCHIVED", "market", marketID, requestID, "", map[string]any{}); err != nil {
		return ArchiveResult{}, err
	}
	if err := emitOutboxTx(ctx, tx, marketID, OutboxTopicMarket, "", ""); err != nil {
		return ArchiveResult{}, err
	}
	var ts time.Time
	if err := tx.QueryRow(ctx, `SELECT archived_at FROM market.markets WHERE id=$1`, uuidParam(marketID)).Scan(&ts); err != nil {
		return ArchiveResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return ArchiveResult{}, err
	}
	return ArchiveResult{MarketID: marketID, Status: "archived", ArchivedAt: formatTS(ts)}, nil
}

// SeasonSettlementReport is the immutable season report body.
type SeasonSettlementReport struct {
	SchemaVersion  int                         `json:"schema_version"`
	SettlementID   string                      `json:"settlement_id"`
	MarketID       string                      `json:"market_id"`
	Name           string                      `json:"name"`
	SeasonNo       int                         `json:"season_no"`
	SeasonLabel    string                      `json:"season_label"`
	StartDate      string                      `json:"start_date"`
	EndDate        string                      `json:"end_date"`
	TradingDays    int                         `json:"trading_days"`
	SettledAt      string                      `json:"settled_at"`
	RankingMetric  string                      `json:"ranking_metric"`
	Accounts       []SeasonAccountResult       `json:"accounts"`
	Leaderboards   map[string][]LeaderboardRow `json:"leaderboards"`
	Market         SeasonMarketSummary         `json:"market"`
	Surveillance   SeasonSurveillanceSummary   `json:"surveillance"`
	Reconciliation map[string]any              `json:"reconciliation"`
	Disclaimer     string                      `json:"disclaimer"`
}

type SeasonAccountResult struct {
	AccountID           string  `json:"account_id"`
	OwnerType           string  `json:"owner_type"`
	DisplayName         string  `json:"display_name"`
	AIIdentity          string  `json:"ai_identity,omitempty"`
	AIStyle             string  `json:"ai_style,omitempty"`
	InitialCapitalCents int64   `json:"initial_capital_cents"`
	EquityCents         int64   `json:"equity_cents"`
	AbsoluteReturn      string  `json:"absolute_return"`
	NormalizedReturn    *string `json:"normalized_return"`
	ActiveDays          int     `json:"active_days"`
	SeasonDays          int     `json:"season_days"`
	SampleSufficient    bool    `json:"sample_sufficient"`
	Drawdown            *string `json:"drawdown"`
	Sharpe              *string `json:"sharpe"`
	WinRate             *string `json:"win_rate"`
	TurnoverCents       int64   `json:"turnover_cents"`
	FeesPaidCents       int64   `json:"fees_paid_cents"`
	TradeCount          int     `json:"trade_count"`
	BuyCount            int     `json:"buy_count"`
	SellCount           int     `json:"sell_count"`
	StrategyID          *string `json:"strategy_id,omitempty"`
	StrategyVersion     *int    `json:"strategy_version,omitempty"`
}

type SeasonMarketSummary struct {
	TradeCount  int                   `json:"trade_count"`
	Volume      int64                 `json:"volume"`
	AmountCents int64                 `json:"amount_cents"`
	Symbols     []SeasonSymbolSummary `json:"symbols"`
}

type SeasonSymbolSummary struct {
	Symbol         string `json:"symbol"`
	FirstPrevClose int64  `json:"first_prev_close"`
	LastClose      int64  `json:"last_close"`
	Volume         int64  `json:"volume"`
	AmountCents    int64  `json:"amount_cents"`
	TradeCount     int64  `json:"trade_count"`
}

type SeasonSurveillanceSummary struct {
	TotalAlerts  int            `json:"total_alerts"`
	AlertsByType map[string]int `json:"alerts_by_type"`
}

func (s *Service) buildSeasonSettlementReportTx(ctx context.Context, tx pgx.Tx, marketID, settlementID, lastDate string, settledAt time.Time, rec ReconcileResult) (*SeasonSettlementReport, error) {
	var name, seasonLabel, startDate, endDate string
	var seasonNo, tradingDays int
	if err := tx.QueryRow(ctx, `
		SELECT name, season_no, season_label, start_date::text, end_date::text,
		       (SELECT COUNT(*) FROM market.trading_days WHERE market_id=m.id)
		FROM market.markets m WHERE m.id=$1`, uuidParam(marketID)).Scan(
		&name, &seasonNo, &seasonLabel, &startDate, &endDate, &tradingDays); err != nil {
		return nil, err
	}
	type acctRow struct {
		id, ownerType, display, identity, style string
		initial                                 int64
	}
	rows, err := tx.Query(ctx, `
		SELECT a.id::text, a.owner_type, COALESCE(ap.name, a.display_name),
		       COALESCE(ap.identity, ''), COALESCE(ap.style, ''), a.initial_capital
		FROM market.accounts a
		LEFT JOIN market.ai_participants ap ON ap.account_id=a.id
		WHERE a.market_id=$1 AND a.owner_type IN ('user','ai')
		ORDER BY a.id`, uuidParam(marketID))
	if err != nil {
		return nil, err
	}
	var accts []acctRow
	for rows.Next() {
		var a acctRow
		if err := rows.Scan(&a.id, &a.ownerType, &a.display, &a.identity, &a.style, &a.initial); err != nil {
			rows.Close()
			return nil, err
		}
		accts = append(accts, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	report := &SeasonSettlementReport{
		SchemaVersion: 1, SettlementID: settlementID, MarketID: marketID,
		Name: name, SeasonNo: seasonNo, SeasonLabel: seasonLabel,
		StartDate: startDate, EndDate: endDate, TradingDays: tradingDays,
		SettledAt: formatTS(settledAt), RankingMetric: "normalized_return",
		Disclaimer:   "本报告来自多人机共享模拟市场，仅用于模拟与学习，不构成任何投资建议。",
		Leaderboards: map[string][]LeaderboardRow{},
		Reconciliation: map[string]any{
			"run_id": rec.RunID, "passed": rec.Passed, "trade_date": lastDate, "checks": rec.Checks,
		},
	}
	allRows := make([]LeaderboardRow, 0, len(accts))
	humanRows := make([]LeaderboardRow, 0)
	aiRows := make([]LeaderboardRow, 0)
	for _, a := range accts {
		ownerType := a.ownerType
		if ownerType == "user" {
			ownerType = "human"
		}
		var equity, turnover, fees int64
		var absText, normText, drawText, sharpeText, winText pgtype.Text
		var activeDays int
		var sample bool
		err := tx.QueryRow(ctx, `
			SELECT equity, absolute_return_pct::text, normalized_return_pct::text, active_days,
			       sample_sufficient, drawdown_pct::text, sharpe::text, win_rate::text, turnover, fees_paid
			FROM market.account_equity_daily
			WHERE market_id=$1 AND account_id=$2 AND trade_date=$3`,
			uuidParam(marketID), uuidParam(a.id), pgDateParam(lastDate)).Scan(
			&equity, &absText, &normText, &activeDays, &sample, &drawText, &sharpeText, &winText,
			&turnover, &fees)
		if err != nil {
			return nil, fmt.Errorf("final equity snapshot for account %s: %w", a.id, err)
		}
		var tradeCount, buyCount, sellCount int
		if err := tx.QueryRow(ctx, `
			SELECT COUNT(*), COUNT(*) FILTER (WHERE f.side='buy'), COUNT(*) FILTER (WHERE f.side='sell')
			FROM market.order_fills f
			JOIN market.trades t ON t.id=f.trade_id
			WHERE t.market_id=$1 AND f.account_id=$2`, uuidParam(marketID), uuidParam(a.id)).Scan(
			&tradeCount, &buyCount, &sellCount); err != nil {
			return nil, err
		}
		var strategyID pgtype.Text
		var strategyVersion pgtype.Int4
		err = tx.QueryRow(ctx, `
			SELECT strategy_id::text, strategy_version FROM market.strategy_bindings
			WHERE account_id=$1 ORDER BY (status='active') DESC, created_at DESC LIMIT 1`,
			uuidParam(a.id)).Scan(&strategyID, &strategyVersion)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		absReturn := absText.String
		if absReturn == "" {
			absReturn = "0.00000000"
		}
		res := SeasonAccountResult{
			AccountID: a.id, OwnerType: ownerType, DisplayName: a.display,
			AIIdentity: a.identity, AIStyle: a.style, InitialCapitalCents: a.initial,
			EquityCents: equity, AbsoluteReturn: absReturn, NormalizedReturn: nt(normText),
			ActiveDays: activeDays, SeasonDays: tradingDays, SampleSufficient: sample,
			Drawdown: nt(drawText), Sharpe: nt(sharpeText), WinRate: nt(winText),
			TurnoverCents: turnover, FeesPaidCents: fees, TradeCount: tradeCount,
			BuyCount: buyCount, SellCount: sellCount,
		}
		if strategyID.Valid {
			sid := strategyID.String
			res.StrategyID = &sid
		}
		if strategyVersion.Valid {
			sv := int(strategyVersion.Int32)
			res.StrategyVersion = &sv
		}
		report.Accounts = append(report.Accounts, res)
		row := LeaderboardRow{
			AccountID: a.id, OwnerType: ownerType, DisplayName: a.display,
			AIIdentity: a.identity, AIStyle: a.style, AbsoluteReturn: absReturn,
			NormalizedReturn: res.NormalizedReturn, Drawdown: res.Drawdown, Sharpe: res.Sharpe,
			WinRate: res.WinRate, TurnoverCents: turnover, FeesPaidCents: fees,
			ActiveDays: activeDays, SeasonDays: tradingDays, SampleSufficient: sample, EquityCents: equity,
		}
		allRows = append(allRows, row)
		if ownerType == "ai" {
			aiRows = append(aiRows, row)
		} else {
			humanRows = append(humanRows, row)
		}
	}
	if report.Accounts == nil {
		report.Accounts = []SeasonAccountResult{}
	}
	report.Leaderboards["total"] = rankLeaderboardRows(allRows, "normalized_return")
	report.Leaderboards["human"] = rankLeaderboardRows(humanRows, "normalized_return")
	report.Leaderboards["ai"] = rankLeaderboardRows(aiRows, "normalized_return")

	// Market summary.
	var tradeCount int
	var volume, amount int64
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*), COALESCE(SUM(qty), 0)::bigint, COALESCE(SUM(price * qty), 0)::bigint
		FROM market.trades WHERE market_id=$1`, uuidParam(marketID)).Scan(&tradeCount, &volume, &amount); err != nil {
		return nil, err
	}
	report.Market = SeasonMarketSummary{TradeCount: tradeCount, Volume: volume, AmountCents: amount}
	symRows, err := tx.Query(ctx, `
		SELECT ms.symbol,
		       COALESCE((SELECT sd.prev_close FROM market.symbol_days sd
		                 WHERE sd.market_id=ms.market_id AND sd.symbol=ms.symbol
		                 ORDER BY sd.trade_date LIMIT 1), ms.prev_close, 0)::bigint,
		       COALESCE((SELECT sd.close FROM market.symbol_days sd
		                 WHERE sd.market_id=ms.market_id AND sd.symbol=ms.symbol AND sd.close IS NOT NULL
		                 ORDER BY sd.trade_date DESC LIMIT 1), ms.last_price, ms.prev_close, 0)::bigint,
		       COALESCE((SELECT SUM(sd.volume) FROM market.symbol_days sd
		                 WHERE sd.market_id=ms.market_id AND sd.symbol=ms.symbol), 0)::bigint,
		       COALESCE((SELECT SUM(sd.amount) FROM market.symbol_days sd
		                 WHERE sd.market_id=ms.market_id AND sd.symbol=ms.symbol), 0)::bigint,
		       COALESCE((SELECT SUM(sd.trade_count) FROM market.symbol_days sd
		                 WHERE sd.market_id=ms.market_id AND sd.symbol=ms.symbol), 0)::bigint
		FROM market.market_symbols ms WHERE ms.market_id=$1 ORDER BY ms.symbol`, uuidParam(marketID))
	if err != nil {
		return nil, err
	}
	report.Market.Symbols = []SeasonSymbolSummary{}
	for symRows.Next() {
		var sym SeasonSymbolSummary
		if err := symRows.Scan(&sym.Symbol, &sym.FirstPrevClose, &sym.LastClose, &sym.Volume, &sym.AmountCents, &sym.TradeCount); err != nil {
			symRows.Close()
			return nil, err
		}
		report.Market.Symbols = append(report.Market.Symbols, sym)
	}
	symRows.Close()
	if err := symRows.Err(); err != nil {
		return nil, err
	}
	// Surveillance summary.
	alertRows, err := tx.Query(ctx, `
		SELECT alert_type, COUNT(*)::int FROM market.surveillance_alerts
		WHERE market_id=$1 GROUP BY alert_type ORDER BY alert_type`, uuidParam(marketID))
	if err != nil {
		return nil, err
	}
	report.Surveillance.AlertsByType = map[string]int{}
	for alertRows.Next() {
		var typ string
		var n int
		if err := alertRows.Scan(&typ, &n); err != nil {
			alertRows.Close()
			return nil, err
		}
		report.Surveillance.AlertsByType[typ] = n
		report.Surveillance.TotalAlerts += n
	}
	alertRows.Close()
	if err := alertRows.Err(); err != nil {
		return nil, err
	}
	return report, nil
}

// rankLeaderboardRows sorts rows (sufficient ranked by metric desc, then
// insufficient appended) and assigns rank for sufficient rows.
func rankLeaderboardRows(rows []LeaderboardRow, metric string) []LeaderboardRow {
	out := make([]LeaderboardRow, len(rows))
	copy(out, rows)
	metricValue := func(r LeaderboardRow) float64 {
		var s *string
		switch metric {
		case "absolute_return":
			s = &r.AbsoluteReturn
		case "risk_adjusted":
			s = r.Sharpe
		default:
			s = r.NormalizedReturn
		}
		if s == nil {
			return math.Inf(-1)
		}
		f, err := strconv.ParseFloat(*s, 64)
		if err != nil {
			return math.Inf(-1)
		}
		return f
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.SampleSufficient != b.SampleSufficient {
			return a.SampleSufficient
		}
		va, vb := metricValue(a), metricValue(b)
		if va != vb {
			return va > vb
		}
		return a.AccountID < b.AccountID
	})
	rank := 0
	for i := range out {
		if out[i].SampleSufficient {
			rank++
			r := rank
			out[i].Rank = &r
		} else {
			out[i].Rank = nil
		}
	}
	return out
}

type clockRules struct {
	Enabled          bool
	PreOpenMS        int64
	OpeningAuctionMS int64
	ContinuousMS     int64
	ClosingAuctionMS int64
	AutoNextDay      bool
}

func parseClockRules(raw []byte) (clockRules, bool) {
	if len(raw) == 0 {
		return clockRules{}, false
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(raw, &payload); err != nil {
		return clockRules{}, false
	}
	clockRaw, ok := payload["clock"]
	if !ok {
		return clockRules{}, false
	}
	var cfg map[string]any
	if err := json.Unmarshal(clockRaw, &cfg); err != nil {
		return clockRules{}, false
	}
	enabled, _ := cfg["enabled"].(bool)
	if !enabled {
		return clockRules{}, false
	}
	num := func(key string, def int64) int64 {
		if v, ok := cfg[key].(float64); ok && v >= 0 {
			return int64(v)
		}
		return def
	}
	out := clockRules{
		Enabled:          true,
		PreOpenMS:        num("pre_open_ms", 0),
		OpeningAuctionMS: num("opening_auction_ms", 1000),
		ContinuousMS:     num("continuous_ms", 5000),
		ClosingAuctionMS: num("closing_auction_ms", 1000),
	}
	if v, ok := cfg["auto_next_day"].(bool); ok {
		out.AutoNextDay = v
	}
	if out.OpeningAuctionMS <= 0 {
		out.OpeningAuctionMS = 1000
	}
	if out.ContinuousMS <= 0 {
		out.ContinuousMS = 5000
	}
	if out.ClosingAuctionMS <= 0 {
		out.ClosingAuctionMS = 1000
	}
	return out, true
}

// MarketsWithClock lists non-draft markets whose rules enable the controller
// compressed trading clock.
func (s *Service) MarketsWithClock(ctx context.Context) ([]string, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT id::text FROM market.markets
		WHERE status IN ('preopen','trading','closed')
		  AND COALESCE(rules->'clock'->>'enabled', 'false') = 'true'
		ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// StepTradingClock advances a market whose rules.clock is enabled by at most
// one phase (or one next-day roll) based on phase_started_at elapsed time.
func (s *Service) StepTradingClock(ctx context.Context, marketID, triggeredBy string) (bool, error) {
	if _, err := UUIDString(marketID); err != nil {
		return false, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	var status, phase, tradeDate string
	var started time.Time
	var rulesRaw []byte
	if err := s.Pool.QueryRow(ctx, `
		SELECT status, phase, trade_date::text, phase_started_at, rules
		FROM market.markets WHERE id=$1`, uuidParam(marketID)).Scan(
		&status, &phase, &tradeDate, &started, &rulesRaw); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, fmt.Errorf("%w: market %s", ErrNotFound, marketID)
		}
		return false, err
	}
	cfg, ok := parseClockRules(rulesRaw)
	if !ok {
		return false, nil
	}
	reqID := "clock:" + strings.TrimSpace(triggeredBy)
	elapsed := time.Since(started)
	if status == "preopen" || status == "trading" {
		switch phase {
		case string(engine.PhasePreOpen):
			if elapsed < time.Duration(cfg.PreOpenMS)*time.Millisecond {
				return false, nil
			}
			if _, err := s.SetMarketPhase(ctx, marketID, string(engine.PhaseOpeningAuction), 0, reqID); err != nil {
				return false, err
			}
			return true, nil
		case string(engine.PhaseOpeningAuction):
			if elapsed < time.Duration(cfg.OpeningAuctionMS)*time.Millisecond {
				return false, nil
			}
			if _, err := s.SetMarketPhase(ctx, marketID, string(engine.PhaseContinuous), 0, reqID); err != nil {
				return false, err
			}
			return true, nil
		case string(engine.PhaseContinuous):
			if elapsed < time.Duration(cfg.ContinuousMS)*time.Millisecond {
				return false, nil
			}
			if _, err := s.SetMarketPhase(ctx, marketID, string(engine.PhaseClosingAuction), 0, reqID); err != nil {
				return false, err
			}
			return true, nil
		case string(engine.PhaseClosingAuction):
			if elapsed < time.Duration(cfg.ClosingAuctionMS)*time.Millisecond {
				return false, nil
			}
			if _, err := s.RequestCloseDay(ctx, marketID, 0, reqID); err != nil {
				return false, err
			}
			return true, nil
		case string(engine.PhaseClosed):
			if status != "trading" || !cfg.AutoNextDay {
				return false, nil
			}
			if _, err := s.AdvanceTradingDay(ctx, marketID, 0, reqID); err != nil {
				if errors.Is(err, ErrMarketState) || errors.Is(err, ErrClosePending) {
					return false, nil
				}
				return false, err
			}
			return true, nil
		}
	}
	return false, nil
}
