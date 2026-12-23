package marketpg

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"quantsage/market/internal/domain"
)

var (
	ErrNotFound       = errors.New("not found")
	ErrConflict       = errors.New("conflict")
	ErrInvalidRequest = errors.New("invalid request")
	ErrNotCancelable  = errors.New("order not cancelable")
	ErrLeaseLost      = errors.New("engine lease lost")
	ErrNoWork         = errors.New("no pending engine work")
	ErrNoLease        = errors.New("engine lease not held")
)

// NotCancelableError carries the terminal status that blocks a cancel request.
type NotCancelableError struct {
	Status domain.OrderStatus
}

func (e *NotCancelableError) Error() string {
	return fmt.Sprintf("order is not cancelable in status %s", e.Status)
}

func (e *NotCancelableError) Unwrap() error { return ErrNotCancelable }

// Service groups the persistence-facing operations of a single PostgreSQL
// market database. All methods are safe for concurrent use through pgxpool.
type Service struct {
	Pool *pgxpool.Pool
}

func NewService(pool *pgxpool.Pool) *Service { return &Service{Pool: pool} }

func uuidParam(id string) pgtype.UUID {
	if id == "" {
		return pgtype.UUID{}
	}
	var u pgtype.UUID
	if err := u.Scan(id); err != nil {
		panic("invalid uuid passed to uuidParam: " + id)
	}
	return u
}

func uuidText(u pgtype.UUID) string {
	if !u.Valid {
		return ""
	}
	return u.String()
}

func parseDate(s string) (time.Time, error) {
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid date %q: %w", s, err)
	}
	return t, nil
}

func dateText(t time.Time) string { return t.UTC().Format("2006-01-02") }

func pgDate(s string) (pgtype.Date, error) {
	t, err := parseDate(s)
	if err != nil {
		return pgtype.Date{}, err
	}
	return pgtype.Date{Time: t, Valid: true}, nil
}

func pgDatePtr(s string) (pgtype.Date, error) {
	if s == "" {
		return pgtype.Date{}, nil
	}
	return pgDate(s)
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic("json marshal failed: " + err.Error())
	}
	return b
}

func requestFingerprint(req SubmitOrderRequest) string {
	raw := fmt.Sprintf("%s|%s|%s|%s|%d|%d|%s|%d|%s",
		req.Symbol, req.Side, req.OrderType, req.TIF, req.PriceCents, req.Qty,
		req.StrategyID, req.StrategyVersion, req.BacktestRunID)
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func placeholders(start, count int) string {
	parts := make([]string, count)
	for i := 0; i < count; i++ {
		parts[i] = "$" + fmt.Sprint(start+i)
	}
	return strings.Join(parts, ",")
}

// Ledger account IDs are deterministic per market/owner/key so intake,
// settlement, adjustment and reconciliation all address the same rows.

func cashIssuerLedgerID(marketID string) string {
	return DeterministicUUID("market:system:"+marketID, "cash_issuer")
}

func feeIncomeLedgerID(marketID string) string {
	return DeterministicUUID("market:system:"+marketID, "fee_income")
}

func securitiesIssuerLedgerID(marketID, symbol string) string {
	return DeterministicUUID("market:system:"+marketID, "securities_issuer:"+symbol)
}

func participantCashLedgerID(marketID, accountID string) string {
	return DeterministicUUID("market:participant:"+marketID+":"+accountID, "CNY")
}

func participantStockLedgerID(marketID, accountID, symbol string) string {
	return DeterministicUUID("market:participant:"+marketID+":"+accountID, "STOCK:"+symbol)
}

func ensureBalancesForAccount(ctx context.Context, tx pgx.Tx, ledgerAccountID string, buckets ...string) error {
	for _, bucket := range buckets {
		if _, err := tx.Exec(ctx, `
			INSERT INTO market.balances (ledger_account_id, bucket, amount, version)
			VALUES ($1, $2, 0, 0)
			ON CONFLICT (ledger_account_id, bucket) DO NOTHING`,
			uuidParam(ledgerAccountID), bucket); err != nil {
			return err
		}
	}
	return nil
}

func ensureSystemAccounts(ctx context.Context, tx pgx.Tx, marketID string) error {
	for _, item := range []struct {
		id   string
		kind string
	}{
		{cashIssuerLedgerID(marketID), "cash_issuer"},
		{feeIncomeLedgerID(marketID), "fee_income"},
	} {
		if _, err := tx.Exec(ctx, `
			INSERT INTO market.ledger_accounts (id, market_id, account_id, system_kind, asset_type, symbol)
			VALUES ($1, $2, NULL, $3, 'CNY', NULL)
			ON CONFLICT (id) DO NOTHING`,
			uuidParam(item.id), uuidParam(marketID), item.kind); err != nil {
			return err
		}
		if err := ensureBalancesForAccount(ctx, tx, item.id, "available"); err != nil {
			return err
		}
	}
	return nil
}

func ensureSecuritiesIssuer(ctx context.Context, tx pgx.Tx, marketID, symbol string) (string, error) {
	id := securitiesIssuerLedgerID(marketID, symbol)
	if _, err := tx.Exec(ctx, `
		INSERT INTO market.ledger_accounts (id, market_id, account_id, system_kind, asset_type, symbol)
		VALUES ($1, $2, NULL, 'securities_issuer', 'STOCK', $3)
		ON CONFLICT (id) DO NOTHING`,
		uuidParam(id), uuidParam(marketID), symbol); err != nil {
		return "", err
	}
	if err := ensureBalancesForAccount(ctx, tx, id, "available"); err != nil {
		return "", err
	}
	return id, nil
}

func ensureParticipantLedgerAccounts(ctx context.Context, tx pgx.Tx, marketID, accountID string, symbols ...string) (string, map[string]string, error) {
	cashID := participantCashLedgerID(marketID, accountID)
	if _, err := tx.Exec(ctx, `
		INSERT INTO market.ledger_accounts (id, market_id, account_id, system_kind, asset_type, symbol)
		VALUES ($1, $2, $3, NULL, 'CNY', NULL)
		ON CONFLICT (id) DO NOTHING`,
		uuidParam(cashID), uuidParam(marketID), uuidParam(accountID)); err != nil {
		return "", nil, err
	}
	if err := ensureBalancesForAccount(ctx, tx, cashID, "available", "frozen"); err != nil {
		return "", nil, err
	}
	stockIDs := make(map[string]string, len(symbols))
	for _, symbol := range symbols {
		stockID := participantStockLedgerID(marketID, accountID, symbol)
		if _, err := tx.Exec(ctx, `
			INSERT INTO market.ledger_accounts (id, market_id, account_id, system_kind, asset_type, symbol)
			VALUES ($1, $2, $3, NULL, 'STOCK', $4)
			ON CONFLICT (id) DO NOTHING`,
			uuidParam(stockID), uuidParam(marketID), uuidParam(accountID), symbol); err != nil {
			return "", nil, err
		}
		if err := ensureBalancesForAccount(ctx, tx, stockID, "available", "frozen", "locked"); err != nil {
			return "", nil, err
		}
		stockIDs[symbol] = stockID
	}
	return cashID, stockIDs, nil
}

type balanceState struct {
	LedgerAccountID string
	AccountID       string
	SystemKind      string
	AssetType       string
	Symbol          string
	Bucket          string
	Amount          int64
	Version         int64
}

type lockedLedgerAccount struct {
	ID         string
	AccountID  string
	SystemKind string
	AssetType  string
	Symbol     string
	Balances   map[string]*balanceState
}

// lockLedgerAccounts locks all balance rows for the given ledger account IDs in
// ascending (ledger_account_id, bucket) order, following SPEC §5.3 lock order.
func lockLedgerAccounts(ctx context.Context, tx pgx.Tx, ledgerAccountIDs []string) (map[string]*lockedLedgerAccount, error) {
	unique := make([]string, 0, len(ledgerAccountIDs))
	seen := make(map[string]bool, len(ledgerAccountIDs))
	for _, id := range ledgerAccountIDs {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		unique = append(unique, id)
	}
	if len(unique) == 0 {
		return map[string]*lockedLedgerAccount{}, nil
	}
	sort.Strings(unique)
	args := make([]any, len(unique))
	for i, id := range unique {
		args[i] = uuidParam(id)
	}
	query := fmt.Sprintf(`
		SELECT la.id::text, COALESCE(la.account_id::text, ''), COALESCE(la.system_kind, ''),
		       la.asset_type, COALESCE(la.symbol, ''), b.bucket, b.amount, b.version
		FROM market.ledger_accounts la
		JOIN market.balances b ON b.ledger_account_id = la.id
		WHERE la.id IN (%s)
		ORDER BY la.id, b.bucket
		FOR UPDATE OF b`, placeholders(1, len(unique)))
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]*lockedLedgerAccount, len(unique))
	for rows.Next() {
		var id, accountID, systemKind, assetType, symbol, bucket string
		var amount, version int64
		if err := rows.Scan(&id, &accountID, &systemKind, &assetType, &symbol, &bucket, &amount, &version); err != nil {
			return nil, err
		}
		acc := out[id]
		if acc == nil {
			acc = &lockedLedgerAccount{
				ID: id, AccountID: accountID, SystemKind: systemKind,
				AssetType: assetType, Symbol: symbol, Balances: make(map[string]*balanceState),
			}
			out[id] = acc
		}
		acc.Balances[bucket] = &balanceState{
			LedgerAccountID: id, AccountID: accountID, SystemKind: systemKind,
			AssetType: assetType, Symbol: symbol, Bucket: bucket, Amount: amount, Version: version,
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, id := range unique {
		if out[id] == nil {
			return nil, fmt.Errorf("%w: ledger account %s or its balances not found", ErrNotFound, id)
		}
	}
	return out, nil
}

type ledgerEntryInput struct {
	LedgerAccountID string
	Bucket          domain.Bucket
	Delta           int64
}

type ledgerTxInput struct {
	ID                  string
	MarketID            string
	Type                domain.TxType
	RefType             string
	RefID               string
	IdempotencyKey      string
	EngineSeq           *int64
	AdjustmentRequestID string
	ActorUserID         *int64
	Entries             []ledgerEntryInput
}

func validateLedgerEntries(accounts map[string]*lockedLedgerAccount, entries []ledgerEntryInput) error {
	if len(entries) == 0 {
		return fmt.Errorf("ledger transaction has no entries")
	}
	assetTotals := make(map[string]int64)
	for _, entry := range entries {
		acc, ok := accounts[entry.LedgerAccountID]
		if !ok {
			return fmt.Errorf("%w: ledger account %s not locked", ErrConflict, entry.LedgerAccountID)
		}
		switch acc.AssetType {
		case "CNY":
			if acc.SystemKind != "" && entry.Bucket != domain.BucketAvailable {
				return fmt.Errorf("system account %s only allows available bucket", acc.ID)
			}
			if acc.SystemKind == "" && entry.Bucket != domain.BucketAvailable && entry.Bucket != domain.BucketFrozen {
				return fmt.Errorf("cash account %s does not allow bucket %s", acc.ID, entry.Bucket)
			}
		case "STOCK":
			if acc.SystemKind != "" && entry.Bucket != domain.BucketAvailable {
				return fmt.Errorf("system account %s only allows available bucket", acc.ID)
			}
		default:
			return fmt.Errorf("unknown asset type %s", acc.AssetType)
		}
		assetTotals[acc.AssetType] += entry.Delta
	}
	for asset, total := range assetTotals {
		if total != 0 {
			return fmt.Errorf("unbalanced ledger entries for asset %s: delta=%d", asset, total)
		}
	}
	return nil
}

// postLedgerTx inserts an append-only ledger_tx with its ledger_entries and
// updates already-locked balances atomically. It validates per-asset balance
// and participant non-negativity (I1/I2) before writing.
func postLedgerTx(ctx context.Context, tx pgx.Tx, accounts map[string]*lockedLedgerAccount, input ledgerTxInput) error {
	if input.ID == "" || input.MarketID == "" || input.IdempotencyKey == "" || input.Type == "" {
		return fmt.Errorf("incomplete ledger transaction")
	}
	filtered := make([]ledgerEntryInput, 0, len(input.Entries))
	for _, entry := range input.Entries {
		if entry.Delta == 0 {
			continue
		}
		filtered = append(filtered, entry)
	}
	if err := validateLedgerEntries(accounts, filtered); err != nil {
		return err
	}
	// Validate participant non-negativity against locked balances.
	next := make(map[string]int64)
	for _, entry := range filtered {
		key := entry.LedgerAccountID + "\x00" + string(entry.Bucket)
		if _, ok := next[key]; !ok {
			bs := accounts[entry.LedgerAccountID].Balances[string(entry.Bucket)]
			if bs == nil {
				return fmt.Errorf("missing balance row for %s/%s", entry.LedgerAccountID, entry.Bucket)
			}
			next[key] = bs.Amount
		}
		next[key] += entry.Delta
	}
	for key, amount := range next {
		parts := strings.SplitN(key, "\x00", 2)
		acc := accounts[parts[0]]
		if acc.SystemKind == "" && amount < 0 {
			return fmt.Errorf("%w: participant ledger account %s bucket %s would become %d",
				ErrConflict, acc.ID, parts[1], amount)
		}
	}
	var adjReqID, engineSeq, actorUserID any
	if input.AdjustmentRequestID != "" {
		adjReqID = uuidParam(input.AdjustmentRequestID)
	}
	if input.EngineSeq != nil {
		engineSeq = *input.EngineSeq
	}
	if input.ActorUserID != nil {
		actorUserID = *input.ActorUserID
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO market.ledger_tx (id, market_id, tx_type, ref_type, ref_id, idempotency_key,
			engine_seq, adjustment_request_id, actor_user_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		uuidParam(input.ID), uuidParam(input.MarketID), string(input.Type),
		input.RefType, input.RefID, input.IdempotencyKey,
		engineSeq, adjReqID, actorUserID); err != nil {
		return err
	}
	lineNo := 0
	for _, entry := range filtered {
		lineNo++
		if _, err := tx.Exec(ctx, `
			INSERT INTO market.ledger_entries (tx_id, line_no, ledger_account_id, bucket, delta)
			VALUES ($1, $2, $3, $4, $5)`,
			uuidParam(input.ID), lineNo, uuidParam(entry.LedgerAccountID), string(entry.Bucket), entry.Delta); err != nil {
			return err
		}
	}
	// Apply balance deltas using the locked versions we read.
	for _, entry := range filtered {
		acc := accounts[entry.LedgerAccountID]
		bs := acc.Balances[string(entry.Bucket)]
		newAmount := bs.Amount + entry.Delta
		if _, err := tx.Exec(ctx, `
			UPDATE market.balances
			SET amount = $1, version = version + 1, updated_at = now()
			WHERE ledger_account_id = $2 AND bucket = $3`,
			newAmount, uuidParam(entry.LedgerAccountID), string(entry.Bucket)); err != nil {
			return err
		}
		bs.Amount = newAmount
		bs.Version++
	}
	return nil
}

func beginTx(ctx context.Context, pool *pgxpool.Pool) (pgx.Tx, error) {
	return pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
}
