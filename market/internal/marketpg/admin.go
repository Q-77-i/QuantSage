package marketpg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"quantsage/market/internal/domain"
)

type AdjustmentRequest struct {
	ID                    string
	MarketID              string
	TargetAccountID       string
	TargetLedgerAccountID string
	ContraLedgerAccountID string
	AssetType             string
	Symbol                string
	DeltaCents            int64
	Reason                string
	ActorUserID           int64
	RelatedRefType        string
	RelatedRefID          string
	IdempotencyKey        string
	AdjustmentType        string
}

type AdjustmentOutcome struct {
	RequestID    string
	Status       string
	Replayed     bool
	TargetBefore map[string]int64
	TargetAfter  map[string]int64
	ContraBefore map[string]int64
	ContraAfter  map[string]int64
	ExecutedTxID string
}

func snapshotBucketAmounts(acc *lockedLedgerAccount) map[string]int64 {
	out := map[string]int64{
		string(domain.BucketAvailable): 0,
		string(domain.BucketFrozen):    0,
		string(domain.BucketLocked):    0,
	}
	if acc != nil {
		for bucket, bs := range acc.Balances {
			out[bucket] = bs.Amount
		}
	}
	return out
}

func insertAudit(ctx context.Context, tx pgx.Tx, marketID string, actorUserID *int64, action, targetType, targetID, requestID, reason string, payload any) error {
	var actor any
	if actorUserID != nil {
		actor = *actorUserID
	}
	if payload == nil {
		payload = map[string]any{}
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO market.admin_audit (market_id, actor_user_id, action, target_type, target_id,
			request_id, payload, reason)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		uuidParam(marketID), actor, action, targetType, targetID, requestID, mustJSON(payload), reason)
	return err
}

// ApplyAdjustment appends a balanced adjustment request + ledger transaction +
// audit. It never mutates historical trades/entries and only supports adding
// or removing available balances/securities (SPEC I14 / §2.5).
func (s *Service) ApplyAdjustment(ctx context.Context, req AdjustmentRequest) (AdjustmentOutcome, error) {
	if _, err := UUIDString(req.MarketID); err != nil {
		return AdjustmentOutcome{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if _, err := UUIDString(req.TargetAccountID); err != nil {
		return AdjustmentOutcome{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if req.AdjustmentType == "" {
		req.AdjustmentType = "manual"
	}
	if req.IdempotencyKey == "" {
		return AdjustmentOutcome{}, fmt.Errorf("%w: idempotency key is required", ErrInvalidRequest)
	}
	if req.DeltaCents == 0 {
		return AdjustmentOutcome{}, fmt.Errorf("%w: delta must be non-zero", ErrInvalidRequest)
	}
	if req.Reason == "" {
		return AdjustmentOutcome{}, fmt.Errorf("%w: reason is required", ErrInvalidRequest)
	}
	if req.AssetType != "CNY" && req.AssetType != "STOCK" {
		return AdjustmentOutcome{}, fmt.Errorf("%w: invalid asset type %q", ErrInvalidRequest, req.AssetType)
	}
	if req.AssetType == "STOCK" && req.Symbol == "" {
		return AdjustmentOutcome{}, fmt.Errorf("%w: symbol is required for stock adjustment", ErrInvalidRequest)
	}
	if req.AssetType == "CNY" && req.Symbol != "" {
		return AdjustmentOutcome{}, fmt.Errorf("%w: symbol must be empty for CNY adjustment", ErrInvalidRequest)
	}
	requestID := req.ID
	if requestID == "" {
		requestID = NewUUID()
	}
	if _, err := UUIDString(requestID); err != nil {
		return AdjustmentOutcome{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	targetLedger := req.TargetLedgerAccountID
	if targetLedger == "" {
		if req.AssetType == "CNY" {
			targetLedger = participantCashLedgerID(req.MarketID, req.TargetAccountID)
		} else {
			targetLedger = participantStockLedgerID(req.MarketID, req.TargetAccountID, req.Symbol)
		}
	}
	if _, err := UUIDString(targetLedger); err != nil {
		return AdjustmentOutcome{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	contraLedger := req.ContraLedgerAccountID
	if contraLedger == "" {
		if req.AssetType == "CNY" {
			contraLedger = cashIssuerLedgerID(req.MarketID)
		} else {
			contraLedger = securitiesIssuerLedgerID(req.MarketID, req.Symbol)
		}
	}
	if _, err := UUIDString(contraLedger); err != nil {
		return AdjustmentOutcome{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if targetLedger == contraLedger {
		return AdjustmentOutcome{}, fmt.Errorf("%w: target and contra ledger accounts must differ", ErrInvalidRequest)
	}
	tx, err := beginTx(ctx, s.Pool)
	if err != nil {
		return AdjustmentOutcome{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var marketStatus string
	if err := tx.QueryRow(ctx, `SELECT status FROM market.markets WHERE id=$1 FOR SHARE`,
		uuidParam(req.MarketID)).Scan(&marketStatus); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return AdjustmentOutcome{}, fmt.Errorf("%w: market %s", ErrNotFound, req.MarketID)
		}
		return AdjustmentOutcome{}, err
	}
	if marketStatus == "settled" || marketStatus == "archived" {
		return AdjustmentOutcome{}, fmt.Errorf("%w: market status %s is read-only", ErrMarketState, marketStatus)
	}
	var requestedBy any
	if req.ActorUserID != 0 {
		requestedBy = req.ActorUserID
	}
	// Ensure the system / participant ledger accounts referenced by the
	// adjustment request exist before inserting the request row (FK check).
	if err := ensureSystemAccounts(ctx, tx, req.MarketID); err != nil {
		return AdjustmentOutcome{}, err
	}
	if req.AssetType == "STOCK" {
		if _, err := ensureSecuritiesIssuer(ctx, tx, req.MarketID, req.Symbol); err != nil {
			return AdjustmentOutcome{}, err
		}
		if _, _, err := ensureParticipantLedgerAccounts(ctx, tx, req.MarketID, req.TargetAccountID, req.Symbol); err != nil {
			return AdjustmentOutcome{}, err
		}
	} else {
		if _, _, err := ensureParticipantLedgerAccounts(ctx, tx, req.MarketID, req.TargetAccountID); err != nil {
			return AdjustmentOutcome{}, err
		}
	}
	// Reserve the idempotency key before touching balances.
	var insertedID string
	err = tx.QueryRow(ctx, `
		INSERT INTO market.adjustment_requests (
			id, market_id, target_account_id, target_ledger_account_id, contra_ledger_account_id,
			adjustment_type, asset_type, symbol, delta_amount, reason, related_ref_type, related_ref_id,
			before_balance, after_balance, requested_by, idempotency_key, status
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, '{}', '{}', $13, $14, 'validated')
		ON CONFLICT (market_id, idempotency_key) DO NOTHING
		RETURNING id::text`,
		uuidParam(requestID), uuidParam(req.MarketID), uuidParam(req.TargetAccountID),
		uuidParam(targetLedger), uuidParam(contraLedger), req.AdjustmentType, req.AssetType,
		nullableString(req.Symbol), req.DeltaCents, req.Reason, req.RelatedRefType, req.RelatedRefID,
		requestedBy, req.IdempotencyKey).Scan(&insertedID)
	if errors.Is(err, pgx.ErrNoRows) {
		existing, err := s.loadAdjustmentByIdempotency(ctx, tx, req.MarketID, req.IdempotencyKey)
		if err != nil {
			return AdjustmentOutcome{}, err
		}
		same := existing.TargetAccountID == req.TargetAccountID &&
			existing.TargetLedgerAccountID == targetLedger &&
			existing.ContraLedgerAccountID == contraLedger &&
			existing.AssetType == req.AssetType && existing.Symbol == req.Symbol &&
			existing.DeltaCents == req.DeltaCents && existing.Reason == req.Reason
		if !same {
			return AdjustmentOutcome{}, fmt.Errorf("%w: ADJUSTMENT_IDEMPOTENCY_CONFLICT", ErrConflict)
		}
		existing.Replayed = true
		return existing.AdjustmentOutcome, tx.Commit(ctx)
	}
	if err != nil {
		if isUniqueViolation(err) {
			return AdjustmentOutcome{}, fmt.Errorf("%w: adjustment request id already exists", ErrConflict)
		}
		return AdjustmentOutcome{}, err
	}

	var accountExists bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM market.accounts WHERE id=$1 AND market_id=$2)`,
		uuidParam(req.TargetAccountID), uuidParam(req.MarketID)).Scan(&accountExists); err != nil {
		return AdjustmentOutcome{}, err
	}
	if !accountExists {
		return AdjustmentOutcome{}, fmt.Errorf("%w: account %s", ErrNotFound, req.TargetAccountID)
	}
	accounts, err := lockLedgerAccounts(ctx, tx, []string{targetLedger, contraLedger})
	if err != nil {
		return AdjustmentOutcome{}, err
	}
	targetAcc, contraAcc := accounts[targetLedger], accounts[contraLedger]
	if targetAcc.AssetType != req.AssetType || targetAcc.AccountID != req.TargetAccountID ||
		targetAcc.Symbol != req.Symbol {
		return AdjustmentOutcome{}, fmt.Errorf("%w: target ledger account mismatch", ErrInvalidRequest)
	}
	if contraAcc.AssetType != req.AssetType || contraAcc.SystemKind == "" || contraAcc.Symbol != req.Symbol {
		return AdjustmentOutcome{}, fmt.Errorf("%w: contra ledger account must be a matching system account", ErrInvalidRequest)
	}
	beforeTarget := snapshotBucketAmounts(targetAcc)
	beforeContra := snapshotBucketAmounts(contraAcc)

	// For stock adjustments, validate/consume available lots before posting so
	// a failed validation cannot leave the ledger mutated.
	var stockLots []struct {
		ID           string
		RemainingQty int64
		CostBasis    int64
	}
	if req.AssetType == "STOCK" && req.DeltaCents < 0 {
		need := -req.DeltaCents
		rows, err := tx.Query(ctx, `
			SELECT id::text, remaining_qty - frozen_qty, cost_basis_remaining
			FROM market.position_lots
			WHERE market_id=$1 AND account_id=$2 AND symbol=$3
			  AND sellable_date <= (SELECT trade_date FROM market.markets WHERE id=$1)
			  AND remaining_qty > frozen_qty
			ORDER BY buy_date, lot_seq
			FOR UPDATE`,
			uuidParam(req.MarketID), uuidParam(req.TargetAccountID), req.Symbol)
		if err != nil {
			return AdjustmentOutcome{}, err
		}
		for rows.Next() {
			var item struct {
				ID           string
				RemainingQty int64
				CostBasis    int64
			}
			if err := rows.Scan(&item.ID, &item.RemainingQty, &item.CostBasis); err != nil {
				rows.Close()
				return AdjustmentOutcome{}, err
			}
			if need == 0 {
				continue
			}
			stockLots = append(stockLots, item)
			need -= item.RemainingQty
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return AdjustmentOutcome{}, err
		}
		if need > 0 {
			return AdjustmentOutcome{}, fmt.Errorf("%w: insufficient available stock lots for negative adjustment", ErrConflict)
		}
	}

	adjustedTarget := make(map[string]int64, len(beforeTarget))
	for k, v := range beforeTarget {
		adjustedTarget[k] = v + req.DeltaCents
	}
	if req.DeltaCents < 0 && adjustedTarget[string(domain.BucketAvailable)] < 0 {
		return AdjustmentOutcome{}, fmt.Errorf("%w: adjustment would overdraw target available balance", ErrConflict)
	}
	txID := NewUUID()
	actor := req.ActorUserID
	var actorPtr *int64
	if actor != 0 {
		actorPtr = &actor
	}
	if err := postLedgerTx(ctx, tx, accounts, ledgerTxInput{
		ID: txID, MarketID: req.MarketID, Type: domain.TxAdjustment,
		RefType: "adjustment_request", RefID: requestID, IdempotencyKey: "adjust:" + requestID,
		AdjustmentRequestID: requestID, ActorUserID: actorPtr,
		Entries: []ledgerEntryInput{
			{LedgerAccountID: targetLedger, Bucket: domain.BucketAvailable, Delta: req.DeltaCents},
			{LedgerAccountID: contraLedger, Bucket: domain.BucketAvailable, Delta: -req.DeltaCents},
		},
	}); err != nil {
		return AdjustmentOutcome{}, err
	}
	if req.AssetType == "STOCK" {
		tradeDateText := ""
		if err := tx.QueryRow(ctx, `SELECT trade_date::text FROM market.markets WHERE id=$1`,
			uuidParam(req.MarketID)).Scan(&tradeDateText); err != nil {
			return AdjustmentOutcome{}, err
		}
		if req.DeltaCents > 0 {
			lotID := DeterministicUUID("market:"+req.MarketID+":lot", "adjust:"+requestID)
			if _, err := tx.Exec(ctx, `
				INSERT INTO market.position_lots (id, market_id, account_id, symbol, buy_date, sellable_date,
					qty, remaining_qty, frozen_qty, cost_price, cost_fees, cost_basis_remaining, realized_pnl, unlocked_qty)
				VALUES ($1, $2, $3, $4, $5, $5, $6, $6, 0, 0, 0, 0, 0, $6)`,
				uuidParam(lotID), uuidParam(req.MarketID), uuidParam(req.TargetAccountID), req.Symbol,
				pgDateParam(tradeDateText), req.DeltaCents); err != nil {
				return AdjustmentOutcome{}, err
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO market.positions (account_id, symbol, market_id, total_qty, available_qty, frozen_qty, locked_qty, version)
				VALUES ($1, $2, $3, $4, $4, 0, 0, 0)
				ON CONFLICT (account_id, symbol) DO UPDATE
				SET total_qty = market.positions.total_qty + EXCLUDED.total_qty,
				    available_qty = market.positions.available_qty + EXCLUDED.available_qty,
				    version = market.positions.version + 1, updated_at = now()`,
				uuidParam(req.TargetAccountID), req.Symbol, uuidParam(req.MarketID), req.DeltaCents); err != nil {
				return AdjustmentOutcome{}, err
			}
		} else {
			remaining := -req.DeltaCents
			for _, lot := range stockLots {
				if remaining == 0 {
					break
				}
				take := lot.RemainingQty
				if take > remaining {
					take = remaining
				}
				var costTake int64
				if take == lot.RemainingQty {
					costTake = lot.CostBasis
				} else if lot.CostBasis > 0 {
					costTake = roundHalfUpInt(lot.CostBasis*take, lot.RemainingQty)
				}
				if _, err := tx.Exec(ctx, `
					UPDATE market.position_lots
					SET remaining_qty = remaining_qty - $2,
					    cost_basis_remaining = cost_basis_remaining - $3
					WHERE id = $1`, uuidParam(lot.ID), take, costTake); err != nil {
					return AdjustmentOutcome{}, err
				}
				remaining -= take
			}
			tag, err := tx.Exec(ctx, `
				UPDATE market.positions
				SET total_qty = total_qty - $3, available_qty = available_qty - $3,
				    version = version + 1, updated_at = now()
				WHERE account_id=$1 AND symbol=$2 AND available_qty >= $3`,
				uuidParam(req.TargetAccountID), req.Symbol, -req.DeltaCents)
			if err != nil {
				return AdjustmentOutcome{}, err
			}
			if tag.RowsAffected() != 1 {
				return AdjustmentOutcome{}, fmt.Errorf("%w: position unavailable for negative stock adjustment", ErrConflict)
			}
		}
	}
	afterContra := make(map[string]int64, len(beforeContra))
	for k, v := range beforeContra {
		afterContra[k] = v - req.DeltaCents
	}
	beforePayload := map[string]any{"target": beforeTarget, "contra": beforeContra}
	afterPayload := map[string]any{"target": adjustedTarget, "contra": afterContra}
	if _, err := tx.Exec(ctx, `
		UPDATE market.adjustment_requests
		SET before_balance=$2, after_balance=$3, status='applied',
		    executed_tx_id=$4, executed_at=now()
		WHERE id=$1`,
		uuidParam(requestID), mustJSON(beforePayload), mustJSON(afterPayload), uuidParam(txID)); err != nil {
		return AdjustmentOutcome{}, err
	}
	if err := insertAudit(ctx, tx, req.MarketID, actorPtr, "ADJUSTMENT_APPLIED",
		"adjustment_request", requestID, req.IdempotencyKey, req.Reason, map[string]any{
			"before": beforePayload, "after": afterPayload, "executed_tx_id": txID,
			"related_ref_type": req.RelatedRefType, "related_ref_id": req.RelatedRefID,
			"adjustment_type": req.AdjustmentType,
		}); err != nil {
		return AdjustmentOutcome{}, err
	}
	if err := emitOutboxTx(ctx, tx, req.MarketID, OutboxTopicAccount, "", req.TargetAccountID); err != nil {
		return AdjustmentOutcome{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return AdjustmentOutcome{}, err
	}
	return AdjustmentOutcome{
		RequestID: requestID, Status: "applied",
		TargetBefore: beforeTarget, TargetAfter: adjustedTarget,
		ContraBefore: beforeContra, ContraAfter: afterContra,
		ExecutedTxID: txID,
	}, nil
}

type existingAdjustment struct {
	AdjustmentOutcome
	TargetAccountID       string
	TargetLedgerAccountID string
	ContraLedgerAccountID string
	AssetType             string
	Symbol                string
	DeltaCents            int64
	Reason                string
	ExecutedTxID          string
}

func (s *Service) loadAdjustmentByIdempotency(ctx context.Context, tx pgx.Tx, marketID, key string) (existingAdjustment, error) {
	var row existingAdjustment
	var beforeRaw, afterRaw []byte
	err := tx.QueryRow(ctx, `
		SELECT id::text, status, target_account_id::text, target_ledger_account_id::text,
		       contra_ledger_account_id::text, asset_type, COALESCE(symbol, ''), delta_amount, reason,
		       before_balance, after_balance, COALESCE(executed_tx_id::text, '')
		FROM market.adjustment_requests
		WHERE market_id=$1 AND idempotency_key=$2`,
		uuidParam(marketID), key).Scan(
		&row.RequestID, &row.Status, &row.TargetAccountID, &row.TargetLedgerAccountID,
		&row.ContraLedgerAccountID, &row.AssetType, &row.Symbol, &row.DeltaCents, &row.Reason,
		&beforeRaw, &afterRaw, &row.ExecutedTxID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return existingAdjustment{}, fmt.Errorf("%w: adjustment request", ErrNotFound)
		}
		return existingAdjustment{}, err
	}
	var beforePayload, afterPayload struct {
		Target map[string]int64 `json:"target"`
		Contra map[string]int64 `json:"contra"`
	}
	if err := json.Unmarshal(beforeRaw, &beforePayload); err != nil {
		return existingAdjustment{}, err
	}
	if err := json.Unmarshal(afterRaw, &afterPayload); err != nil {
		return existingAdjustment{}, err
	}
	row.AdjustmentOutcome.TargetBefore = beforePayload.Target
	row.AdjustmentOutcome.ContraBefore = beforePayload.Contra
	row.AdjustmentOutcome.TargetAfter = afterPayload.Target
	row.AdjustmentOutcome.ContraAfter = afterPayload.Contra
	row.AdjustmentOutcome.ExecutedTxID = row.ExecutedTxID
	return row, nil
}

func nullableString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

type RebuildResult struct {
	MarketID         string   `json:"market_id"`
	BalancesUpdated  int      `json:"balances_updated"`
	PositionsUpdated int      `json:"positions_updated"`
	Differences      []string `json:"differences"`
	AuditID          int64    `json:"audit_id"`
}

// RebuildProjections rebuilds the balances projection from ledger_entries and
// the positions projection from position_lots + lot realized P&L. It never
// edits ledger_tx/ledger_entries/position_lots and appends an admin_audit row.
func (s *Service) RebuildProjections(ctx context.Context, marketID string, actorUserID *int64, reason string) (RebuildResult, error) {
	if _, err := UUIDString(marketID); err != nil {
		return RebuildResult{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if reason == "" {
		reason = "projection rebuild"
	}
	tx, err := beginTx(ctx, s.Pool)
	if err != nil {
		return RebuildResult{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var tradeDateText string
	if err := tx.QueryRow(ctx, `SELECT trade_date::text FROM market.markets WHERE id=$1 FOR SHARE`,
		uuidParam(marketID)).Scan(&tradeDateText); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return RebuildResult{}, fmt.Errorf("%w: market %s", ErrNotFound, marketID)
		}
		return RebuildResult{}, err
	}
	res := RebuildResult{MarketID: marketID}

	// 1) Rebuild balances from ledger_entries.
	projected := make(map[string]map[string]int64) // ledger_account_id -> bucket -> amount
	rows, err := tx.Query(ctx, `
		SELECT le.ledger_account_id::text, le.bucket, COALESCE(SUM(le.delta), 0)::bigint
		FROM market.ledger_entries le
		JOIN market.ledger_tx lt ON lt.id = le.tx_id
		JOIN market.ledger_accounts la ON la.id = le.ledger_account_id
		WHERE lt.market_id=$1 AND la.market_id=$1
		GROUP BY le.ledger_account_id, le.bucket`, uuidParam(marketID))
	if err != nil {
		return RebuildResult{}, err
	}
	for rows.Next() {
		var id, bucket string
		var amount int64
		if err := rows.Scan(&id, &bucket, &amount); err != nil {
			rows.Close()
			return RebuildResult{}, err
		}
		if projected[id] == nil {
			projected[id] = map[string]int64{}
		}
		projected[id][bucket] = amount
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return RebuildResult{}, err
	}
	// Lock all balance rows for this market's ledger accounts.
	rows, err = tx.Query(ctx, `
		SELECT b.ledger_account_id::text, b.bucket, b.amount
		FROM market.balances b
		JOIN market.ledger_accounts la ON la.id = b.ledger_account_id
		WHERE la.market_id=$1
		ORDER BY b.ledger_account_id, b.bucket
		FOR UPDATE OF b`, uuidParam(marketID))
	if err != nil {
		return RebuildResult{}, err
	}
	type balanceRow struct {
		id, bucket string
		amount     int64
	}
	var current []balanceRow
	for rows.Next() {
		var r balanceRow
		if err := rows.Scan(&r.id, &r.bucket, &r.amount); err != nil {
			rows.Close()
			return RebuildResult{}, err
		}
		current = append(current, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return RebuildResult{}, err
	}
	seen := make(map[string]bool)
	for _, r := range current {
		want := int64(0)
		if m := projected[r.id]; m != nil {
			want = m[r.bucket]
		}
		seen[r.id+"\x00"+r.bucket] = true
		if r.amount != want {
			res.Differences = append(res.Differences, fmt.Sprintf("balance %s/%s: %d -> %d", r.id, r.bucket, r.amount, want))
			if _, err := tx.Exec(ctx, `
				UPDATE market.balances SET amount=$3, version=version+1, updated_at=now()
				WHERE ledger_account_id=$1 AND bucket=$2`,
				uuidParam(r.id), r.bucket, want); err != nil {
				return RebuildResult{}, err
			}
			res.BalancesUpdated++
		}
	}
	for id, buckets := range projected {
		for bucket, want := range buckets {
			if seen[id+"\x00"+bucket] {
				continue
			}
			res.Differences = append(res.Differences, fmt.Sprintf("missing balance %s/%s -> %d", id, bucket, want))
			if _, err := tx.Exec(ctx, `
				INSERT INTO market.balances (ledger_account_id, bucket, amount, version, updated_at)
				VALUES ($1, $2, $3, 1, now())`,
				uuidParam(id), bucket, want); err != nil {
				return RebuildResult{}, err
			}
			res.BalancesUpdated++
		}
	}

	// 2) Rebuild positions from position_lots.
	type key struct{ account, symbol string }
	type agg struct {
		total, frozen, sellableRem, lockedRem, realized int64
	}
	lots := make(map[key]agg)
	rows, err = tx.Query(ctx, `
		SELECT account_id::text, symbol,
		       COALESCE(SUM(remaining_qty), 0)::bigint,
		       COALESCE(SUM(frozen_qty), 0)::bigint,
		       COALESCE(SUM(CASE WHEN sellable_date <= $2::date THEN remaining_qty ELSE 0 END), 0)::bigint,
		       COALESCE(SUM(CASE WHEN sellable_date > $2::date THEN remaining_qty ELSE 0 END), 0)::bigint,
		       COALESCE(SUM(realized_pnl), 0)::bigint
		FROM market.position_lots WHERE market_id=$1
		GROUP BY account_id, symbol`, uuidParam(marketID), pgDateParam(tradeDateText))
	if err != nil {
		return RebuildResult{}, err
	}
	for rows.Next() {
		var k key
		var a agg
		if err := rows.Scan(&k.account, &k.symbol, &a.total, &a.frozen, &a.sellableRem, &a.lockedRem, &a.realized); err != nil {
			rows.Close()
			return RebuildResult{}, err
		}
		lots[k] = a
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return RebuildResult{}, err
	}
	// Lock current positions.
	rows, err = tx.Query(ctx, `
		SELECT account_id::text, symbol, total_qty, available_qty, frozen_qty, locked_qty, realized_pnl
		FROM market.positions WHERE market_id=$1
		ORDER BY account_id, symbol FOR UPDATE`, uuidParam(marketID))
	if err != nil {
		return RebuildResult{}, err
	}
	type posRow struct {
		k                                    key
		total, available, frozen, locked, rp int64
	}
	var positions []posRow
	for rows.Next() {
		var p posRow
		if err := rows.Scan(&p.k.account, &p.k.symbol, &p.total, &p.available, &p.frozen, &p.locked, &p.rp); err != nil {
			rows.Close()
			return RebuildResult{}, err
		}
		positions = append(positions, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return RebuildResult{}, err
	}
	seenPos := make(map[key]bool)
	for _, p := range positions {
		seenPos[p.k] = true
		a := lots[p.k]
		available := a.sellableRem - a.frozen
		if available < 0 {
			available = 0
		}
		want := posRow{k: p.k, total: a.total, available: available, frozen: a.frozen, locked: a.lockedRem, rp: a.realized}
		if p != want {
			res.Differences = append(res.Differences,
				fmt.Sprintf("position %s/%s: %d/%d/%d/%d rp=%d -> %d/%d/%d/%d rp=%d",
					p.k.account, p.k.symbol, p.total, p.available, p.frozen, p.locked, p.rp,
					want.total, want.available, want.frozen, want.locked, want.rp))
			if _, err := tx.Exec(ctx, `
				UPDATE market.positions
				SET total_qty=$3, available_qty=$4, frozen_qty=$5, locked_qty=$6,
				    realized_pnl=$7, version=version+1, updated_at=now()
				WHERE account_id=$1 AND symbol=$2`,
				uuidParam(p.k.account), p.k.symbol, want.total, want.available, want.frozen, want.locked, want.rp); err != nil {
				return RebuildResult{}, err
			}
			res.PositionsUpdated++
		}
	}
	for k, a := range lots {
		if seenPos[k] {
			continue
		}
		available := a.sellableRem - a.frozen
		if available < 0 {
			available = 0
		}
		res.Differences = append(res.Differences, fmt.Sprintf("missing position %s/%s", k.account, k.symbol))
		if _, err := tx.Exec(ctx, `
			INSERT INTO market.positions (account_id, symbol, market_id, total_qty, available_qty,
				frozen_qty, locked_qty, realized_pnl, version)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 0)`,
			uuidParam(k.account), k.symbol, uuidParam(marketID), a.total, available, a.frozen, a.lockedRem, a.realized); err != nil {
			return RebuildResult{}, err
		}
		res.PositionsUpdated++
	}
	var auditID int64
	var actor any
	if actorUserID != nil {
		actor = *actorUserID
	}
	if err := tx.QueryRow(ctx, `
		INSERT INTO market.admin_audit (market_id, actor_user_id, action, target_type, target_id,
			request_id, payload, reason)
		VALUES ($1, $2, 'PROJECTIONS_REBUILT', 'market', $3, '', $4, $5)
		RETURNING id`,
		uuidParam(marketID), actor, marketID,
		mustJSON(map[string]any{
			"balances_updated": res.BalancesUpdated, "positions_updated": res.PositionsUpdated,
			"differences": res.Differences,
		}), reason).Scan(&auditID); err != nil {
		return RebuildResult{}, err
	}
	res.AuditID = auditID
	// Projection rebuild is a rare admin operation; notify every account in the
	// market so any active private channel re-reads its balances / positions.
	accRows, err := tx.Query(ctx, `SELECT id::text FROM market.accounts WHERE market_id=$1 ORDER BY id`, uuidParam(marketID))
	if err != nil {
		return RebuildResult{}, err
	}
	var accountIDs []string
	for accRows.Next() {
		var id string
		if err := accRows.Scan(&id); err != nil {
			accRows.Close()
			return RebuildResult{}, err
		}
		accountIDs = append(accountIDs, id)
	}
	accRows.Close()
	if err := accRows.Err(); err != nil {
		return RebuildResult{}, err
	}
	for _, accountID := range accountIDs {
		if err := emitOutboxTx(ctx, tx, marketID, OutboxTopicAccount, "", accountID); err != nil {
			return RebuildResult{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return RebuildResult{}, err
	}
	return res, nil
}
