package domain

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

type Asset string

const AssetCNY Asset = "CNY"

func StockAsset(symbol string) Asset { return Asset("STOCK:" + symbol) }

func (a Asset) Valid() bool {
	return a == AssetCNY || (strings.HasPrefix(string(a), "STOCK:") && len(a) > len("STOCK:"))
}

type Bucket string

const (
	BucketAvailable Bucket = "available"
	BucketFrozen    Bucket = "frozen"
	BucketLocked    Bucket = "locked"
)

type AccountKind string

const (
	AccountCash             AccountKind = "cash"
	AccountSecurity         AccountKind = "security"
	AccountSystemCashIssuer AccountKind = "cash_issuer"
	AccountSystemSecIssuer  AccountKind = "securities_issuer"
	AccountSystemFeeIncome  AccountKind = "fee_income"
)

// LedgerAccount is a double-entry account. Participant accounts always carry
// an owner; system accounts may go negative and only hold the available bucket.
type LedgerAccount struct {
	ID      string
	OwnerID string
	Asset   Asset
	Kind    AccountKind
}

func (a LedgerAccount) IsSystem() bool {
	switch a.Kind {
	case AccountSystemCashIssuer, AccountSystemSecIssuer, AccountSystemFeeIncome:
		return true
	default:
		return false
	}
}

func (a LedgerAccount) AllowedBucket(bucket Bucket) bool {
	switch a.Kind {
	case AccountCash:
		return bucket == BucketAvailable || bucket == BucketFrozen
	case AccountSecurity:
		return bucket == BucketAvailable || bucket == BucketFrozen || bucket == BucketLocked
	case AccountSystemCashIssuer, AccountSystemSecIssuer, AccountSystemFeeIncome:
		return bucket == BucketAvailable
	default:
		return false
	}
}

const (
	CashIssuerAccountID = "sys:cash_issuer"
	FeeIncomeAccountID  = "sys:fee_income"
)

func CashAccountID(ownerID string) string { return "acct:" + ownerID + ":cash" }

func SecurityAccountID(ownerID, symbol string) string {
	return "acct:" + ownerID + ":stock:" + symbol
}

func SecuritiesIssuerAccountID(symbol string) string {
	return "sys:securities_issuer:" + symbol
}

type TxType string

const (
	TxGenesisFunding    TxType = "genesis_funding"
	TxInitialAllocation TxType = "initial_allocation"
	TxFreezeBuy         TxType = "freeze_buy"
	TxFreezeSell        TxType = "freeze_sell"
	TxSettleTrade       TxType = "settle_trade"
	TxRelease           TxType = "release"
	TxUnlockT1          TxType = "unlock_t1"
	TxAdjustment        TxType = "adjustment"
)

var validTxTypes = map[TxType]bool{
	TxGenesisFunding: true, TxInitialAllocation: true, TxFreezeBuy: true, TxFreezeSell: true,
	TxSettleTrade: true, TxRelease: true, TxUnlockT1: true, TxAdjustment: true,
}

// Entry is one line of a double-entry transaction. Asset is implied by the
// referenced LedgerAccount.
type Entry struct {
	LineNo          int
	LedgerAccountID string
	Bucket          Bucket
	Delta           int64
}

// Transaction is an immutable balanced ledger posting.
type Transaction struct {
	ID                  string
	Type                TxType
	RefType             string
	RefID               string
	IdempotencyKey      string
	EngineSeq           int64
	AdjustmentRequestID string
	ActorUserID         string
	Entries             []Entry
}

var (
	ErrIdempotencyConflict = errors.New("idempotency key reused with different transaction")
	ErrUnbalanced          = errors.New("ledger transaction is not balanced per asset")
	ErrUnknownAccount      = errors.New("unknown ledger account")
	ErrInsufficientBalance = errors.New("insufficient ledger balance")
)

type balanceKey struct {
	accountID string
	bucket    Bucket
}

// orderFeeState tracks an order's cumulative filled notional and fees already
// assessed. SettleTrade uses it to allocate order-level fees incrementally
// across partial fills (SPEC v5.3).
type orderFeeState struct {
	FilledGrossCents int64
	CommissionCents  int64
	StampTaxCents    int64
}

func (s *orderFeeState) value() orderFeeState {
	if s == nil {
		return orderFeeState{}
	}
	return *s
}

type Ledger struct {
	accounts     map[string]LedgerAccount
	balances     map[balanceKey]int64
	txs          map[string]Transaction
	idem         map[string]string
	txLog        []Transaction
	reservations map[string]*Reservation // order ID -> reservation
	lots         map[string]*PositionLot
	lotOrder     []string
	orderFees    map[string]*orderFeeState // order ID -> cumulative fee state
}

func NewLedger() *Ledger {
	return &Ledger{
		accounts:     make(map[string]LedgerAccount),
		balances:     make(map[balanceKey]int64),
		txs:          make(map[string]Transaction),
		idem:         make(map[string]string),
		reservations: make(map[string]*Reservation),
		lots:         make(map[string]*PositionLot),
		orderFees:    make(map[string]*orderFeeState),
	}
}

// AddAccount registers a ledger account. Re-registering an identical account
// is a no-op; conflicting definitions fail.
func (l *Ledger) AddAccount(acc LedgerAccount) error {
	if acc.ID == "" || !acc.Asset.Valid() {
		return fmt.Errorf("invalid ledger account %+v", acc)
	}
	if existing, ok := l.accounts[acc.ID]; ok {
		if existing == acc {
			return nil
		}
		return fmt.Errorf("ledger account %s already registered with different fields", acc.ID)
	}
	switch acc.Kind {
	case AccountCash:
		if acc.Asset != AssetCNY || acc.OwnerID == "" {
			return fmt.Errorf("cash account %s requires CNY and owner", acc.ID)
		}
	case AccountSecurity:
		if !strings.HasPrefix(string(acc.Asset), "STOCK:") || acc.OwnerID == "" {
			return fmt.Errorf("security account %s requires STOCK asset and owner", acc.ID)
		}
	case AccountSystemCashIssuer, AccountSystemFeeIncome:
		if acc.Asset != AssetCNY {
			return fmt.Errorf("system cash account %s requires CNY", acc.ID)
		}
	case AccountSystemSecIssuer:
		if !strings.HasPrefix(string(acc.Asset), "STOCK:") {
			return fmt.Errorf("securities issuer account %s requires STOCK asset", acc.ID)
		}
	default:
		return fmt.Errorf("unknown account kind %q", acc.Kind)
	}
	l.accounts[acc.ID] = acc
	return nil
}

// EnsureSystemAccounts registers the cash issuer and fee income accounts.
// Securities issuer accounts are created lazily per symbol.
func (l *Ledger) EnsureSystemAccounts() error {
	if err := l.AddAccount(LedgerAccount{ID: CashIssuerAccountID, Asset: AssetCNY, Kind: AccountSystemCashIssuer}); err != nil {
		return err
	}
	return l.AddAccount(LedgerAccount{ID: FeeIncomeAccountID, Asset: AssetCNY, Kind: AccountSystemFeeIncome})
}

func (l *Ledger) ensureSecuritiesIssuer(symbol string) error {
	return l.AddAccount(LedgerAccount{
		ID: SecuritiesIssuerAccountID(symbol), Asset: StockAsset(symbol), Kind: AccountSystemSecIssuer,
	})
}

// EnsureParticipant registers a participant's cash and (for each symbol) stock
// ledger accounts. It is idempotent.
func (l *Ledger) EnsureParticipant(ownerID string, symbols ...string) error {
	if ownerID == "" {
		return fmt.Errorf("participant owner id is required")
	}
	if err := l.AddAccount(LedgerAccount{
		ID: CashAccountID(ownerID), OwnerID: ownerID, Asset: AssetCNY, Kind: AccountCash,
	}); err != nil {
		return err
	}
	for _, symbol := range symbols {
		if !strings.HasPrefix(string(StockAsset(symbol)), "STOCK:") || len(symbol) == 0 {
			return fmt.Errorf("invalid symbol %q", symbol)
		}
		if err := l.AddAccount(LedgerAccount{
			ID: SecurityAccountID(ownerID, symbol), OwnerID: ownerID, Asset: StockAsset(symbol), Kind: AccountSecurity,
		}); err != nil {
			return err
		}
	}
	return nil
}

// Post validates and atomically applies a balanced transaction. It is
// idempotent by IdempotencyKey: replaying the same transaction ID is a no-op;
// reusing the key with a different transaction ID is a conflict.
func (l *Ledger) Post(tx Transaction) error {
	if tx.ID == "" || tx.IdempotencyKey == "" {
		return fmt.Errorf("transaction id and idempotency key are required")
	}
	if !validTxTypes[tx.Type] {
		return fmt.Errorf("unknown transaction type %q", tx.Type)
	}
	if existingID, ok := l.idem[tx.IdempotencyKey]; ok {
		if existingID == tx.ID {
			return nil
		}
		return fmt.Errorf("%w: key=%s existing=%s new=%s", ErrIdempotencyConflict, tx.IdempotencyKey, existingID, tx.ID)
	}
	if _, ok := l.txs[tx.ID]; ok {
		return fmt.Errorf("duplicate transaction id %s", tx.ID)
	}
	if len(tx.Entries) == 0 {
		return fmt.Errorf("transaction %s has no entries", tx.ID)
	}
	assetTotals := make(map[Asset]int64)
	deltas := make(map[balanceKey]int64)
	copied := tx
	copied.Entries = make([]Entry, len(tx.Entries))
	for i, entry := range tx.Entries {
		acc, ok := l.accounts[entry.LedgerAccountID]
		if !ok {
			return fmt.Errorf("%w: %s", ErrUnknownAccount, entry.LedgerAccountID)
		}
		if !acc.AllowedBucket(entry.Bucket) {
			return fmt.Errorf("bucket %q not allowed for account %s", entry.Bucket, acc.ID)
		}
		key := balanceKey{entry.LedgerAccountID, entry.Bucket}
		next, ok := safeAdd(deltas[key], entry.Delta)
		if !ok {
			return ErrOverflow
		}
		deltas[key] = next
		assetTotal, ok := safeAdd(assetTotals[acc.Asset], entry.Delta)
		if !ok {
			return ErrOverflow
		}
		assetTotals[acc.Asset] = assetTotal
		entry.LineNo = i + 1
		copied.Entries[i] = entry
	}
	for asset, total := range assetTotals {
		if total != 0 {
			return fmt.Errorf("%w: asset=%s delta=%d", ErrUnbalanced, asset, total)
		}
	}
	// Validate participant non-negativity before mutating state.
	for key, delta := range deltas {
		acc := l.accounts[key.accountID]
		result, ok := safeAdd(l.balances[key], delta)
		if !ok {
			return ErrOverflow
		}
		if !acc.IsSystem() && result < 0 {
			return fmt.Errorf("%w: account=%s bucket=%s balance=%d",
				ErrInsufficientBalance, key.accountID, key.bucket, result)
		}
	}
	// Commit.
	for key, delta := range deltas {
		l.balances[key] += delta
	}
	l.txs[tx.ID] = copied
	l.idem[tx.IdempotencyKey] = tx.ID
	l.txLog = append(l.txLog, copied)
	return nil
}

func safeAdd(a, b int64) (int64, bool) {
	sum, err := checkedAdd(a, b)
	if err != nil {
		return 0, false
	}
	return sum, true
}

// Balance returns the balance of one bucket (0 if untouched).
func (l *Ledger) Balance(accountID string, bucket Bucket) int64 {
	return l.balances[balanceKey{accountID, bucket}]
}

// TotalBalance returns the sum across all buckets for a ledger account.
func (l *Ledger) TotalBalance(accountID string) int64 {
	var total int64
	for bucket := range map[Bucket]bool{BucketAvailable: true, BucketFrozen: true, BucketLocked: true} {
		total += l.Balance(accountID, bucket)
	}
	return total
}

// Accounts returns a copy of registered accounts sorted by ID.
func (l *Ledger) Accounts() []LedgerAccount {
	out := make([]LedgerAccount, 0, len(l.accounts))
	for _, acc := range l.accounts {
		out = append(out, acc)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Transactions returns a copy of the append-only transaction log.
func (l *Ledger) Transactions() []Transaction {
	out := make([]Transaction, len(l.txLog))
	copy(out, l.txLog)
	return out
}

// LastTransaction returns the most recent posted transaction.
func (l *Ledger) LastTransaction() (Transaction, bool) {
	if len(l.txLog) == 0 {
		return Transaction{}, false
	}
	return l.txLog[len(l.txLog)-1], true
}

// VerifyDoubleEntry checks I1 for every posted transaction and the global
// per-asset zero-sum conservation across all registered accounts.
func (l *Ledger) VerifyDoubleEntry() error {
	global := make(map[Asset]int64)
	for _, tx := range l.txLog {
		perAsset := make(map[Asset]int64)
		for _, entry := range tx.Entries {
			acc, ok := l.accounts[entry.LedgerAccountID]
			if !ok {
				return fmt.Errorf("tx %s references unknown account %s", tx.ID, entry.LedgerAccountID)
			}
			perAsset[acc.Asset] += entry.Delta
		}
		for asset, total := range perAsset {
			if total != 0 {
				return fmt.Errorf("tx %s asset %s unbalanced: %d", tx.ID, asset, total)
			}
		}
	}
	for _, acc := range l.accounts {
		global[acc.Asset] += l.TotalBalance(acc.ID)
	}
	for asset, total := range global {
		if total != 0 {
			return fmt.Errorf("global asset %s not conserved: %d", asset, total)
		}
	}
	return nil
}

// CheckBasicInvariants verifies I1/I2 plus reservation/lot consistency for
// the in-memory ledger state. It is used by tests and the S1 reconciler seam.
func (l *Ledger) CheckBasicInvariants() error {
	if err := l.VerifyDoubleEntry(); err != nil {
		return err
	}
	for key, amount := range l.balances {
		acc := l.accounts[key.accountID]
		if !acc.IsSystem() && amount < 0 {
			return fmt.Errorf("negative participant balance %s/%s: %d", key.accountID, key.bucket, amount)
		}
	}
	for orderID, res := range l.reservations {
		if res.Status == "RELEASED" && (res.CashRemaining != 0 || res.SecurityRemaining != 0) {
			return fmt.Errorf("released reservation %s still has remaining balances", orderID)
		}
		if res.CashRemaining < 0 || res.CashRemaining > res.CashReserved {
			return fmt.Errorf("reservation %s cash remaining out of range", orderID)
		}
		if res.SecurityRemaining < 0 || res.SecurityRemaining > res.SecurityReserved {
			return fmt.Errorf("reservation %s security remaining out of range", orderID)
		}
		if res.Status == "HELD" && res.Side == SideSell {
			unconsumed := int64(0)
			for _, alloc := range res.LotAllocs {
				unconsumed += alloc.Qty - alloc.ConsumedQty
			}
			if unconsumed != res.SecurityRemaining {
				return fmt.Errorf("reservation %s lot allocations (%d) != security remaining (%d)",
					orderID, unconsumed, res.SecurityRemaining)
			}
		}
	}
	for id, lot := range l.lots {
		if lot.RemainingQty < 0 || lot.FrozenQty < 0 || lot.FrozenQty > lot.RemainingQty || lot.RemainingQty > lot.Qty {
			return fmt.Errorf("lot %s quantities out of range: %+v", id, lot)
		}
	}
	// I10: bucket balances must equal the projection of all posted entries.
	projected := make(map[balanceKey]int64, len(l.balances))
	for _, tx := range l.txLog {
		for _, entry := range tx.Entries {
			key := balanceKey{entry.LedgerAccountID, entry.Bucket}
			next, ok := safeAdd(projected[key], entry.Delta)
			if !ok {
				return ErrOverflow
			}
			projected[key] = next
		}
	}
	for key, balance := range l.balances {
		if projected[key] != balance {
			return fmt.Errorf("balance %s/%s = %d does not match ledger entries projection %d",
				key.accountID, key.bucket, balance, projected[key])
		}
	}
	for key, amount := range projected {
		if amount != 0 {
			if balance, ok := l.balances[key]; !ok || balance != amount {
				return fmt.Errorf("ledger entries project %s/%s = %d but stored balance is %d",
					key.accountID, key.bucket, amount, balance)
			}
		}
	}
	// I3/I4: security balances equal lot sums; frozen securities equal frozen
	// lots and held sell reservation allocations.
	type ownerSymbol struct {
		owner  string
		symbol string
	}
	lotRemaining := make(map[ownerSymbol]int64)
	lotFrozen := make(map[ownerSymbol]int64)
	for _, lot := range l.lots {
		key := ownerSymbol{lot.AccountID, lot.Symbol}
		lotRemaining[key] += lot.RemainingQty
		lotFrozen[key] += lot.FrozenQty
	}
	reservedFrozen := make(map[ownerSymbol]int64)
	for _, res := range l.reservations {
		if res.Status != ReservationHeld || res.Side != SideSell {
			continue
		}
		key := ownerSymbol{res.AccountID, res.Symbol}
		for _, alloc := range res.LotAllocs {
			reservedFrozen[key] += alloc.Qty - alloc.ConsumedQty
		}
	}
	for key, remaining := range lotRemaining {
		accountID := SecurityAccountID(key.owner, key.symbol)
		if l.Balance(accountID, BucketAvailable)+l.Balance(accountID, BucketFrozen)+l.Balance(accountID, BucketLocked) != remaining {
			return fmt.Errorf("security balance for %s/%s does not match lots remaining %d",
				key.owner, key.symbol, remaining)
		}
	}
	for _, acc := range l.accounts {
		if acc.Kind != AccountSecurity {
			continue
		}
		key := ownerSymbol{acc.OwnerID, string(acc.Asset)[len("STOCK:"):]}
		frozen := l.Balance(acc.ID, BucketFrozen)
		if frozen != lotFrozen[key] {
			return fmt.Errorf("frozen securities for %s/%s = %d, lots frozen = %d",
				key.owner, key.symbol, frozen, lotFrozen[key])
		}
		if frozen != reservedFrozen[key] {
			return fmt.Errorf("frozen securities for %s/%s = %d, sell reservations = %d",
				key.owner, key.symbol, frozen, reservedFrozen[key])
		}
	}
	for key, qty := range reservedFrozen {
		if qty != 0 && lotFrozen[key] != qty {
			return fmt.Errorf("sell reservation frozen %s/%s = %d, lots frozen = %d",
				key.owner, key.symbol, qty, lotFrozen[key])
		}
	}
	return nil
}
