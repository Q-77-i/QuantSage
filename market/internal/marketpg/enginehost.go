package marketpg

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"quantsage/market/internal/domain"
	"quantsage/market/internal/engine"
)

// EngineHostConfig configures one shard leader worker.
type EngineHostConfig struct {
	MarketID      string
	ShardID       int
	LeaderID      string
	LeaseTTL      time.Duration
	SnapshotEvery int // take a snapshot every N commands; <=0 disables periodic snapshots
}

// EngineHost runs the deterministic in-memory engine for one shard, commits
// command outputs/journal/snapshots atomically with lease fencing, and
// recovers from the latest snapshot plus journal tail.
type EngineHost struct {
	Pool          *pgxpool.Pool
	cfg           EngineHostConfig
	engine        *engine.Engine
	epoch         int64
	hasLease      bool
	loaded        bool
	needsInitSnap bool
}

func NewEngineHost(pool *pgxpool.Pool, cfg EngineHostConfig) (*EngineHost, error) {
	if _, err := UUIDString(cfg.MarketID); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if cfg.ShardID < 0 {
		return nil, fmt.Errorf("%w: shard_id must be non-negative", ErrInvalidRequest)
	}
	if cfg.LeaderID == "" {
		cfg.LeaderID = "leader-" + NewUUID()
	}
	if cfg.LeaseTTL <= 0 {
		cfg.LeaseTTL = 10 * time.Second
	}
	return &EngineHost{Pool: pool, cfg: cfg}, nil
}

// AcquireLease takes or renews the shard lease per SPEC §3.6. A new leader
// must wait until the previous lease expires; the epoch is incremented on
// every acquisition. Acquiring resets cached engine state in case another
// leader advanced the journal while this host was not leader.
func (h *EngineHost) AcquireLease(ctx context.Context) (int64, error) {
	ttlMS := h.cfg.LeaseTTL.Milliseconds()
	var epoch int64
	err := h.Pool.QueryRow(ctx, `
		INSERT INTO market.shard_leases (shard_id, market_id, leader_id, epoch, expires_at, updated_at)
		VALUES ($1, $2, $3, 1, now() + ($4 * interval '1 millisecond'), now())
		ON CONFLICT (market_id, shard_id) DO UPDATE
		SET leader_id = EXCLUDED.leader_id,
		    epoch = market.shard_leases.epoch + 1,
		    expires_at = EXCLUDED.expires_at,
		    updated_at = now()
		WHERE market.shard_leases.expires_at < now()
		   OR market.shard_leases.leader_id = EXCLUDED.leader_id
		RETURNING epoch`,
		h.cfg.ShardID, uuidParam(h.cfg.MarketID), h.cfg.LeaderID, ttlMS).Scan(&epoch)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, ErrLeaseLost
		}
		return 0, err
	}
	h.epoch = epoch
	h.hasLease = true
	h.loaded = false
	h.engine = nil
	return epoch, nil
}

// RenewLease extends the current leader's lease; it fails with ErrLeaseLost if
// another leader took over or the lease expired.
func (h *EngineHost) RenewLease(ctx context.Context) error {
	if !h.hasLease {
		return ErrNoLease
	}
	ttlMS := h.cfg.LeaseTTL.Milliseconds()
	tag, err := h.Pool.Exec(ctx, `
		UPDATE market.shard_leases
		SET expires_at = now() + ($3 * interval '1 millisecond'), updated_at = now()
		WHERE market_id=$5 AND shard_id=$1 AND leader_id=$2 AND epoch=$4 AND expires_at > now()`,
		h.cfg.ShardID, h.cfg.LeaderID, ttlMS, h.epoch, uuidParam(h.cfg.MarketID))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		h.hasLease = false
		return ErrLeaseLost
	}
	return nil
}

// ReleaseLease expires the current leader's lease immediately (graceful stop).
func (h *EngineHost) ReleaseLease(ctx context.Context) error {
	if !h.hasLease {
		return nil
	}
	_, err := h.Pool.Exec(ctx, `
		UPDATE market.shard_leases
		SET expires_at = now(), updated_at = now()
		WHERE market_id=$4 AND shard_id=$1 AND leader_id=$2 AND epoch=$3`,
		h.cfg.ShardID, h.cfg.LeaderID, h.epoch, uuidParam(h.cfg.MarketID))
	if err == nil {
		h.hasLease = false
	}
	return err
}

// Epoch returns the current lease epoch.
func (h *EngineHost) Epoch() int64 { return h.epoch }

// LastSeq returns the in-memory engine's last processed command seq (0 when
// the engine is not loaded).
func (h *EngineHost) LastSeq() int64 {
	if h.engine == nil {
		return 0
	}
	return h.engine.LastSeq()
}

// CurrentStateHash returns the hash of the current in-memory engine state.
func (h *EngineHost) CurrentStateHash() (string, error) {
	if h.engine == nil {
		return "", fmt.Errorf("engine not loaded")
	}
	return h.engine.StateHash()
}

func tradeUUID(marketID string, shardID int, tradeDate, engineTradeID string) string {
	ns := fmt.Sprintf("market:%s:shard:%d:date:%s", marketID, shardID, tradeDate)
	return DeterministicUUID(ns, "trade:"+engineTradeID)
}

func taskEventUUID(marketID string, shardID int, tradeDate, engineEventID string) string {
	ns := fmt.Sprintf("market:%s:shard:%d:date:%s", marketID, shardID, tradeDate)
	return DeterministicUUID(ns, "event:"+engineEventID)
}

func orderFillUUID(marketID, tradeUUID, orderID string) string {
	return DeterministicUUID("market:"+marketID+":fill", tradeUUID+":"+orderID)
}

// LoadEngine restores the shard engine from the latest snapshot plus journal
// tail. When no snapshot exists it builds a fresh engine from the persisted
// symbol/day configuration and replays the journal from seq 1.
func (h *EngineHost) LoadEngine(ctx context.Context) error {
	var snapSeq, snapEpoch int64
	var state []byte
	var storedHash string
	err := h.Pool.QueryRow(ctx, `
		SELECT seq, epoch, state, state_hash FROM market.engine_snapshots
		WHERE shard_id=$1 AND market_id=$2 ORDER BY seq DESC LIMIT 1`,
		h.cfg.ShardID, uuidParam(h.cfg.MarketID)).Scan(&snapSeq, &snapEpoch, &state, &storedHash)
	if err == nil {
		sum := sha256.Sum256(state)
		if hex.EncodeToString(sum[:]) != storedHash {
			return fmt.Errorf("snapshot state_hash mismatch at seq %d", snapSeq)
		}
		restored, err := engine.RestoreSnapshot(state)
		if err != nil {
			return fmt.Errorf("restore snapshot seq %d: %w", snapSeq, err)
		}
		if restored.LastSeq() != snapSeq {
			return fmt.Errorf("snapshot seq %d != engine seq %d", snapSeq, restored.LastSeq())
		}
		entries, err := h.loadJournalEntries(ctx, snapSeq)
		if err != nil {
			return err
		}
		if err := engine.ReplayEntries(restored, entries); err != nil {
			return fmt.Errorf("replay journal after snapshot: %w", err)
		}
		h.engine = restored
		h.loaded = true
		h.needsInitSnap = false
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	entries, err := h.loadJournalEntries(ctx, 0)
	if err != nil {
		return err
	}
	cfg, err := h.buildFreshConfig(ctx, len(entries) > 0)
	if err != nil {
		return err
	}
	fresh, err := engine.NewEngine(cfg)
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		if err := engine.ReplayEntries(fresh, entries); err != nil {
			return fmt.Errorf("replay journal from start: %w", err)
		}
		h.needsInitSnap = false
	} else {
		// Persist a seq-0 snapshot in the first fenced command transaction so
		// later recovery never needs to guess the initial phase/config.
		h.needsInitSnap = true
	}
	h.engine = fresh
	h.loaded = true
	return nil
}

func (h *EngineHost) loadJournalEntries(ctx context.Context, afterSeq int64) ([]engine.JournalEntry, error) {
	rows, err := h.Pool.Query(ctx, `
		SELECT seq, payload FROM market.engine_journal
		WHERE shard_id=$1 AND market_id=$2 AND seq > $3 ORDER BY seq`,
		h.cfg.ShardID, uuidParam(h.cfg.MarketID), afterSeq)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var entries []engine.JournalEntry
	expected := afterSeq + 1
	for rows.Next() {
		var seq int64
		var payload []byte
		if err := rows.Scan(&seq, &payload); err != nil {
			return nil, err
		}
		if seq != expected {
			return nil, fmt.Errorf("engine journal seq gap: got %d want %d", seq, expected)
		}
		var entry engine.JournalEntry
		if err := json.Unmarshal(payload, &entry); err != nil {
			return nil, fmt.Errorf("decode journal seq %d: %w", seq, err)
		}
		if entry.Seq != seq {
			return nil, fmt.Errorf("journal row seq %d payload seq %d", seq, entry.Seq)
		}
		entries = append(entries, entry)
		expected++
	}
	return entries, rows.Err()
}

func (h *EngineHost) buildFreshConfig(ctx context.Context, hasJournal bool) (engine.Config, error) {
	var tradeDate, phase string
	if err := h.Pool.QueryRow(ctx, `
		SELECT trade_date::text, phase FROM market.markets WHERE id=$1`,
		uuidParam(h.cfg.MarketID)).Scan(&tradeDate, &phase); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return engine.Config{}, fmt.Errorf("%w: market %s", ErrNotFound, h.cfg.MarketID)
		}
		return engine.Config{}, err
	}
	initialPhase := engine.PhasePreOpen
	if !hasJournal {
		initialPhase = engine.Phase(phase)
		if !initialPhase.Valid() {
			return engine.Config{}, fmt.Errorf("market phase %q is invalid", phase)
		}
	}
	rows, err := h.Pool.Query(ctx, `
		SELECT ms.symbol, sd.prev_close, sd.limit_up, sd.limit_down, ms.status
		FROM market.market_symbols ms
		JOIN market.symbol_days sd
		  ON sd.market_id = ms.market_id AND sd.symbol = ms.symbol
		 AND sd.trade_date = (SELECT trade_date FROM market.markets WHERE id=ms.market_id)
		WHERE ms.market_id=$1 AND ms.shard_id=$2
		ORDER BY ms.symbol`, uuidParam(h.cfg.MarketID), h.cfg.ShardID)
	if err != nil {
		return engine.Config{}, err
	}
	defer rows.Close()
	var symbols []engine.SymbolConfig
	for rows.Next() {
		var sc engine.SymbolConfig
		var status string
		if err := rows.Scan(&sc.Symbol, &sc.PrevCloseCents, &sc.LimitUpCents, &sc.LimitDownCents, &status); err != nil {
			return engine.Config{}, err
		}
		sc.Halted = status == "halted"
		symbols = append(symbols, sc)
	}
	if err := rows.Err(); err != nil {
		return engine.Config{}, err
	}
	return engine.Config{
		TradeDate: domain.Date(tradeDate), InitialPhase: initialPhase, Symbols: symbols,
	}, nil
}

func (h *EngineHost) saveSnapshotTx(ctx context.Context, tx pgx.Tx, seq int64) error {
	state, err := h.engine.Snapshot()
	if err != nil {
		return err
	}
	hash, err := h.engine.StateHash()
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO market.engine_snapshots (shard_id, seq, market_id, epoch, state, state_hash)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (market_id, shard_id, seq) DO NOTHING`,
		h.cfg.ShardID, seq, uuidParam(h.cfg.MarketID), h.epoch, state, hash)
	return err
}

// ProcessNext fences the lease, takes the next pending command, processes it
// deterministically and commits command/output/journal/snapshot in one PG
// transaction. It returns ErrNoWork when the queue is empty and ErrLeaseLost
// when fencing fails (with no state mutation).
func (h *EngineHost) ProcessNext(ctx context.Context) (engine.CommandResult, error) {
	if !h.hasLease {
		return engine.CommandResult{}, ErrNoLease
	}
	if !h.loaded || h.engine == nil {
		if err := h.LoadEngine(ctx); err != nil {
			return engine.CommandResult{}, err
		}
	}
	tx, err := beginTx(ctx, h.Pool)
	if err != nil {
		return engine.CommandResult{}, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback(ctx)
		}
	}()

	// Fencing guard (SPEC §5.3): 0 rows means this leader is stale.
	var guardedEpoch int64
	if err := tx.QueryRow(ctx, `
		UPDATE market.shard_leases SET updated_at=now()
		WHERE market_id=$4 AND shard_id=$1 AND leader_id=$2 AND epoch=$3 AND expires_at > now()
		RETURNING epoch`,
		h.cfg.ShardID, h.cfg.LeaderID, h.epoch, uuidParam(h.cfg.MarketID)).Scan(&guardedEpoch); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			h.hasLease = false
			return engine.CommandResult{}, ErrLeaseLost
		}
		return engine.CommandResult{}, err
	}

	var cmdID int64
	var commandType string
	var payload []byte
	err = tx.QueryRow(ctx, `
		SELECT id, command_type, payload FROM market.engine_commands
		WHERE shard_id=$1 AND market_id=$2 AND status='pending'
		ORDER BY id LIMIT 1
		FOR UPDATE SKIP LOCKED`,
		h.cfg.ShardID, uuidParam(h.cfg.MarketID)).Scan(&cmdID, &commandType, &payload)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return engine.CommandResult{}, ErrNoWork
		}
		return engine.CommandResult{}, err
	}
	var cmd engine.Command
	if err := json.Unmarshal(payload, &cmd); err != nil {
		return engine.CommandResult{}, fmt.Errorf("decode engine command %d: %w", cmdID, err)
	}
	if string(cmd.Type) != commandType {
		return engine.CommandResult{}, fmt.Errorf("engine command %d type mismatch: row=%s payload=%s", cmdID, commandType, cmd.Type)
	}
	if h.needsInitSnap {
		if err := h.saveSnapshotTx(ctx, tx, h.engine.LastSeq()); err != nil {
			return engine.CommandResult{}, err
		}
	}

	beforeSeq := h.engine.LastSeq()
	result, err := h.engine.ProcessCommand(cmd)
	if err != nil {
		h.loaded = false
		h.engine = nil
		return engine.CommandResult{}, fmt.Errorf("engine process seq %d: %w", beforeSeq+1, err)
	}
	// From here on the in-memory engine is mutated; any failure drops the
	// cached engine so the next call reloads committed state from PG.
	fail := func(cause error) (engine.CommandResult, error) {
		h.loaded = false
		h.engine = nil
		return engine.CommandResult{}, cause
	}

	if _, err := tx.Exec(ctx, `
		UPDATE market.engine_commands SET status='done', done_at=now() WHERE id=$1`, cmdID); err != nil {
		return fail(err)
	}
	tradeDate := string(h.engine.TradeDate())
	entry := engine.JournalEntry{Seq: result.Seq, Command: cmd, Result: result}
	if _, err := tx.Exec(ctx, `
		INSERT INTO market.engine_journal (shard_id, seq, market_id, epoch, event_type, payload)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		h.cfg.ShardID, result.Seq, uuidParam(h.cfg.MarketID), h.epoch, string(cmd.Type), mustJSON(entry)); err != nil {
		return fail(fmt.Errorf("insert journal seq %d: %w", result.Seq, err))
	}

	// Persist affected orders and their final states from the engine.
	affectedSet := make(map[string]bool)
	for _, ev := range result.OrderEvents {
		affectedSet[ev.OrderID] = true
	}
	for _, tr := range result.Trades {
		affectedSet[tr.BuyOrderID] = true
		affectedSet[tr.SellOrderID] = true
	}
	affected := make([]string, 0, len(affectedSet))
	for id := range affectedSet {
		affected = append(affected, id)
	}
	sort.Strings(affected)
	prevStatuses, err := loadOrderStatusesForUpdate(ctx, tx, h.cfg.MarketID, affected)
	if err != nil {
		return fail(err)
	}
	rejectReason := make(map[string]string)
	for _, ev := range result.OrderEvents {
		if ev.Event == string(domain.EventEngineReject) {
			rejectReason[ev.OrderID] = ev.Reason
		}
	}
	tradeIDs := make(map[string]string, len(result.Trades))
	for _, tr := range result.Trades {
		tradeIDs[tr.ID] = tradeUUID(h.cfg.MarketID, h.cfg.ShardID, tradeDate, tr.ID)
	}
	for _, orderID := range affected {
		o, ok := h.engine.Order(orderID)
		if !ok {
			return fail(fmt.Errorf("engine order %s missing after command", orderID))
		}
		var reason any
		if r, ok := rejectReason[orderID]; ok {
			reason = r
		}
		var code any
		if o.RejectCode != "" {
			code = string(o.RejectCode)
		}
		newStatus := dbOrderStatus(prevStatuses[orderID], o)
		tag, err := tx.Exec(ctx, `
			UPDATE market.orders
			SET status=$2, filled_qty=$3, remaining_qty=$4, reject_code=$5, reject_reason=$6,
			    engine_seq=$7,
			    terminal_at=CASE WHEN $2 IN ('FILLED','CANCELLED','EXPIRED','REJECTED')
			                     THEN COALESCE(terminal_at, now()) ELSE terminal_at END,
			    updated_at=now(), version=version+1
			WHERE id=$1 AND market_id=$8`,
			uuidParam(orderID), newStatus, o.FilledQty, o.RemainingQty, code, reason,
			o.EngineSeq, uuidParam(h.cfg.MarketID))
		if err != nil {
			return fail(err)
		}
		if tag.RowsAffected() != 1 {
			return fail(fmt.Errorf("order %s not found while persisting seq %d", orderID, result.Seq))
		}
	}
	// Order rows are now locked, so the next order_events seq cannot race with
	// an intake cancel request that locked the same order.
	maxSeqs, err := maxOrderEventSeqs(ctx, tx, affected)
	if err != nil {
		return fail(err)
	}
	for _, tr := range result.Trades {
		tradeID := tradeIDs[tr.ID]
		if _, err := tx.Exec(ctx, `
			INSERT INTO market.trades (id, market_id, shard_id, symbol, trade_date, price, qty,
				buy_order_id, sell_order_id, buy_account_id, sell_account_id, aggressor_side,
				engine_trade_id, engine_seq, settlement_status)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, 'pending')`,
			uuidParam(tradeID), uuidParam(h.cfg.MarketID), h.cfg.ShardID, tr.Symbol,
			pgDateParam(string(tr.TradeDate)), tr.PriceCents, tr.Qty,
			uuidParam(tr.BuyOrderID), uuidParam(tr.SellOrderID),
			uuidParam(tr.BuyerAccountID), uuidParam(tr.SellerAccountID),
			tr.AggressorSide, tr.ID, result.Seq); err != nil {
			return fail(fmt.Errorf("insert trade %s: %w", tr.ID, err))
		}
		for _, side := range []struct {
			orderID   string
			accountID string
			side      domain.Side
		}{
			{tr.BuyOrderID, tr.BuyerAccountID, domain.SideBuy},
			{tr.SellOrderID, tr.SellerAccountID, domain.SideSell},
		} {
			fillID := orderFillUUID(h.cfg.MarketID, tradeID, side.orderID)
			if _, err := tx.Exec(ctx, `
				INSERT INTO market.order_fills (id, trade_id, order_id, account_id, side, price, qty,
					commission, stamp_tax, cash_amount, settlement_status)
				VALUES ($1, $2, $3, $4, $5, $6, $7, 0, 0, $8, 'pending')`,
				uuidParam(fillID), uuidParam(tradeID), uuidParam(side.orderID), uuidParam(side.accountID),
				string(side.side), tr.PriceCents, tr.Qty, tr.PriceCents*tr.Qty); err != nil {
				return fail(fmt.Errorf("insert order fill for %s: %w", tr.ID, err))
			}
		}
		// Update daily market data counters.
		if _, err := tx.Exec(ctx, `
			UPDATE market.symbol_days
			SET open = COALESCE(open, $4),
			    high = CASE WHEN high IS NULL OR $4 > high THEN $4 ELSE high END,
			    low = CASE WHEN low IS NULL OR $4 < low THEN $4 ELSE low END,
			    close = $4,
			    volume = volume + $5,
			    amount = amount + ($4 * $5),
			    trade_count = trade_count + 1
			WHERE market_id=$1 AND symbol=$2 AND trade_date=$3`,
			uuidParam(h.cfg.MarketID), tr.Symbol, pgDateParam(string(h.engine.TradeDate())),
			tr.PriceCents, tr.Qty); err != nil {
			return fail(err)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE market.market_symbols SET last_price=$3 WHERE market_id=$1 AND symbol=$2`,
			uuidParam(h.cfg.MarketID), tr.Symbol, tr.PriceCents); err != nil {
			return fail(err)
		}
	}

	for _, ev := range result.OrderEvents {
		eventType, fromStatus, toStatus, skip := persistEventFor(prevStatuses[ev.OrderID], ev)
		if skip {
			continue
		}
		seq := maxSeqs[ev.OrderID] + 1
		maxSeqs[ev.OrderID] = seq
		var tradeID any
		if ev.TradeID != "" {
			tid, ok := tradeIDs[ev.TradeID]
			if !ok {
				tid = tradeUUID(h.cfg.MarketID, h.cfg.ShardID, tradeDate, ev.TradeID)
			}
			tradeID = uuidParam(tid)
		}
		payload := map[string]any{
			"price_cents": ev.PriceCents,
			"qty":         ev.Qty,
			"reject_code": string(ev.RejectCode),
			"reason":      ev.Reason,
			"event":       ev.Event,
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO market.order_events (order_id, seq, event_type, from_status, to_status,
				trade_id, payload, engine_seq)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			uuidParam(ev.OrderID), seq, eventType, string(fromStatus), string(toStatus),
			tradeID, mustJSON(payload), result.Seq); err != nil {
			return fail(fmt.Errorf("insert order event %s/%d: %w", ev.OrderID, seq, err))
		}
	}

	for _, task := range result.Tasks {
		eventUUID := taskEventUUID(h.cfg.MarketID, h.cfg.ShardID, tradeDate, task.EventID)
		var tradeID, orderID any
		if task.Trade != nil {
			tid, ok := tradeIDs[task.Trade.ID]
			if !ok {
				tid = tradeUUID(h.cfg.MarketID, h.cfg.ShardID, tradeDate, task.Trade.ID)
			}
			tradeID = uuidParam(tid)
		}
		if task.Type == engine.TaskReleaseReservation && task.OrderID != "" {
			orderID = uuidParam(task.OrderID)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO market.settlement_tasks (market_id, shard_id, engine_seq, event_id, engine_event_id,
				task_type, trade_id, order_id, payload, status)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, 'pending')`,
			uuidParam(h.cfg.MarketID), h.cfg.ShardID, result.Seq, uuidParam(eventUUID), task.EventID,
			string(task.Type), tradeID, orderID, mustJSON(task)); err != nil {
			return fail(fmt.Errorf("insert settlement task %s: %w", task.EventID, err))
		}
	}

	if err := emitEngineOutboxTx(ctx, tx, h.cfg.MarketID, commandType, result); err != nil {
		return fail(err)
	}
	if h.cfg.SnapshotEvery > 0 && result.Seq%int64(h.cfg.SnapshotEvery) == 0 {
		if err := h.saveSnapshotTx(ctx, tx, result.Seq); err != nil {
			return fail(fmt.Errorf("save snapshot seq %d: %w", result.Seq, err))
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fail(fmt.Errorf("commit engine seq %d: %w", result.Seq, err))
	}
	committed = true
	if h.needsInitSnap {
		h.needsInitSnap = false
	}
	return result, nil
}

// emitEngineOutboxTx appends WS dirty notifications for one processed engine
// command in the same transaction. Order commands notify the touched symbols
// and accounts; day-level / phase / halt commands additionally notify the
// whole market (which refreshes market.status and every active public symbol
// channel on the relay).
func emitEngineOutboxTx(ctx context.Context, tx pgx.Tx, marketID, commandType string, result engine.CommandResult) error {
	symbolSet := map[string]bool{}
	accountSet := map[string]bool{}
	for _, ev := range result.OrderEvents {
		if ev.Symbol != "" {
			symbolSet[ev.Symbol] = true
		}
		if ev.AccountID != "" {
			accountSet[ev.AccountID] = true
		}
	}
	for _, tr := range result.Trades {
		if tr.Symbol != "" {
			symbolSet[tr.Symbol] = true
		}
		if tr.BuyerAccountID != "" {
			accountSet[tr.BuyerAccountID] = true
		}
		if tr.SellerAccountID != "" {
			accountSet[tr.SellerAccountID] = true
		}
	}
	for _, task := range result.Tasks {
		if task.AccountID != "" {
			accountSet[task.AccountID] = true
		}
	}
	broad := commandType != string(engine.CommandSubmitOrder) && commandType != string(engine.CommandCancelOrder)
	if broad {
		if err := emitOutboxTx(ctx, tx, marketID, OutboxTopicMarket, "", ""); err != nil {
			return err
		}
	}
	symbols := make([]string, 0, len(symbolSet))
	for sym := range symbolSet {
		symbols = append(symbols, sym)
	}
	sort.Strings(symbols)
	for _, sym := range symbols {
		if err := emitOutboxTx(ctx, tx, marketID, OutboxTopicSymbol, sym, ""); err != nil {
			return err
		}
	}
	accounts := make([]string, 0, len(accountSet))
	for acc := range accountSet {
		accounts = append(accounts, acc)
	}
	sort.Strings(accounts)
	for _, acc := range accounts {
		if err := emitOutboxTx(ctx, tx, marketID, OutboxTopicAccount, "", acc); err != nil {
			return err
		}
	}
	return nil
}

// dbOrderStatus maps an engine order state onto the persisted order status
// when intake has concurrently placed the order into PENDING_CANCEL. Active
// fills accumulate under PENDING_CANCEL until the cancel command terminates the
// order (or the order fills completely).
func dbOrderStatus(prevStatus string, o domain.Order) string {
	if prevStatus == string(domain.StatusPendingCancel) {
		switch o.Status {
		case domain.StatusQueued, domain.StatusOpen, domain.StatusPartiallyFilled:
			return string(domain.StatusPendingCancel)
		}
	}
	return string(o.Status)
}

// persistEventFor keeps the persisted order_events timeline a legal state
// machine path even when a fill or termination races with an intake cancel
// request: events for an order already in PENDING_CANCEL are rewritten into the
// PENDING_CANCEL transitions (PARTIAL_FILL stays PENDING_CANCEL, FULL_FILL ends
// FILLED, terminal cancels end CANCELLED, EXPIRE ends EXPIRED).
func persistEventFor(prevStatus string, ev engine.OrderEventRecord) (string, domain.OrderStatus, domain.OrderStatus, bool) {
	if ev.Event == string(domain.EventCancelRequest) {
		// Intake already appended CANCEL_REQUEST when it moved the order to
		// PENDING_CANCEL; keep the engine journal complete but do not duplicate
		// the persisted order event.
		return "", "", "", true
	}
	if prevStatus != string(domain.StatusPendingCancel) {
		return ev.Event, ev.FromStatus, ev.ToStatus, false
	}
	switch ev.Event {
	case string(domain.EventAcceptPartial), string(domain.EventPartialFill),
		string(domain.EventAcceptFull), string(domain.EventFullFill):
		if ev.ToStatus == domain.StatusFilled {
			return string(domain.EventFullFill), domain.StatusPendingCancel, domain.StatusFilled, false
		}
		return string(domain.EventPartialFill), domain.StatusPendingCancel, domain.StatusPendingCancel, false
	case string(domain.EventAcceptOpen):
		// The order was already awaiting cancel; do not expose an OPEN state.
		return "", "", "", true
	case string(domain.EventAcceptIOCCancel), string(domain.EventSelfTradeCancel):
		return string(domain.EventCancelExecute), domain.StatusPendingCancel, domain.StatusCancelled, false
	case string(domain.EventHaltCancel):
		return string(domain.EventHaltCancel), domain.StatusPendingCancel, domain.StatusCancelled, false
	case string(domain.EventExpire):
		return string(domain.EventExpire), domain.StatusPendingCancel, domain.StatusExpired, false
	default:
		return ev.Event, ev.FromStatus, ev.ToStatus, false
	}
}

func loadOrderStatusesForUpdate(ctx context.Context, tx pgx.Tx, marketID string, orderIDs []string) (map[string]string, error) {
	out := make(map[string]string, len(orderIDs))
	if len(orderIDs) == 0 {
		return out, nil
	}
	args := make([]any, 0, len(orderIDs)+1)
	args = append(args, uuidParam(marketID))
	for _, id := range orderIDs {
		args = append(args, uuidParam(id))
	}
	query := fmt.Sprintf(`
		SELECT id::text, status FROM market.orders
		WHERE market_id=$1 AND id IN (%s)
		ORDER BY id FOR UPDATE`, placeholders(2, len(orderIDs)))
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, status string
		if err := rows.Scan(&id, &status); err != nil {
			return nil, err
		}
		out[id] = status
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) != len(orderIDs) {
		return nil, fmt.Errorf("orders missing while locking for engine persistence: got %d want %d", len(out), len(orderIDs))
	}
	return out, nil
}

func pgDateParam(date string) any {
	d, err := pgDate(date)
	if err != nil {
		panic("invalid engine trade date: " + err.Error())
	}
	return d
}

func maxOrderEventSeqs(ctx context.Context, tx pgx.Tx, orderIDs []string) (map[string]int, error) {
	out := make(map[string]int, len(orderIDs))
	if len(orderIDs) == 0 {
		return out, nil
	}
	args := make([]any, len(orderIDs))
	for i, id := range orderIDs {
		args[i] = uuidParam(id)
	}
	query := fmt.Sprintf(`
		SELECT order_id::text, COALESCE(MAX(seq), 0)
		FROM market.order_events WHERE order_id IN (%s) GROUP BY order_id`,
		placeholders(1, len(orderIDs)))
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var seq int
		if err := rows.Scan(&id, &seq); err != nil {
			return nil, err
		}
		out[id] = seq
	}
	return out, rows.Err()
}

// ProcessAll processes pending commands until the queue is empty (or max > 0
// commands have been processed) and returns the number processed.
func (h *EngineHost) ProcessAll(ctx context.Context, max int) (int, error) {
	processed := 0
	for {
		if max > 0 && processed >= max {
			return processed, nil
		}
		_, err := h.ProcessNext(ctx)
		if errors.Is(err, ErrNoWork) {
			return processed, nil
		}
		if err != nil {
			return processed, err
		}
		processed++
	}
}
