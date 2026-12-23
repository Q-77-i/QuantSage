package domain

import "fmt"

const (
	ReservationHeld     = "HELD"
	ReservationReleased = "RELEASED"
)

// LotAllocation records how many shares of a sell reservation were frozen
// against a specific FIFO position lot.
type LotAllocation struct {
	LotID       string
	Qty         int64
	ConsumedQty int64
}

// Reservation is the frozen cash/security backing one order.
type Reservation struct {
	OrderID           string
	AccountID         string
	Side              Side
	Symbol            string
	CashReserved      int64
	CashRemaining     int64
	SecurityReserved  int64
	SecurityRemaining int64
	LotAllocs         []LotAllocation
	Status            string
}

// PositionLot is one FIFO cost-basis lot (corporate actions are out of scope).
type PositionLot struct {
	ID                 string
	AccountID          string
	Symbol             string
	TradeID            string
	BuyDate            Date
	SellableDate       Date
	Qty                int64
	RemainingQty       int64
	FrozenQty          int64
	CostPriceCents     int64
	CostFeesCents      int64
	CostBasisRemaining int64
	RealizedPnLCents   int64
	Unlocked           bool
}

// TradeFill is the settlement input for one matched trade (one buy side and
// one sell side, each with a held reservation).
type TradeFill struct {
	TradeID         string
	BuyOrderID      string
	SellOrderID     string
	Symbol          string
	BuyerAccountID  string
	SellerAccountID string
	PriceCents      int64
	Qty             int64
	TradeDate       Date
	SellableDate    Date
}

// SettleResult exposes the double-entry amounts for projections, events and tests.
// Commission and stamp-tax amounts are the incremental share of the order-level
// cumulative fee allocated to this fill.
type SettleResult struct {
	TradeID                   string
	PriceCents                int64
	Qty                       int64
	BuyerCashDebit            int64
	SellerCashCredit          int64
	BuyerCommission           int64
	SellerCommission          int64
	StampTaxCents             int64
	FeeIncomeCents            int64
	SellerFeeReserveUsedCents int64
	BuyerLotID                string
	RealizedPnLCents          int64
}

// BalanceSnapshot is a copy of an account's bucket balances.
type BalanceSnapshot map[Bucket]int64

type AdjustmentResult struct {
	RequestID    string
	TargetBefore BalanceSnapshot
	TargetAfter  BalanceSnapshot
	ContraBefore BalanceSnapshot
	ContraAfter  BalanceSnapshot
	Delta        int64
}

func (l *Ledger) reservation(orderID string) (*Reservation, error) {
	res, ok := l.reservations[orderID]
	if !ok {
		return nil, fmt.Errorf("reservation for order %s not found", orderID)
	}
	return res, nil
}

// ReservationView returns a copy of an order's reservation.
func (l *Ledger) ReservationView(orderID string) (Reservation, bool) {
	res, ok := l.reservations[orderID]
	if !ok {
		return Reservation{}, false
	}
	copied := *res
	copied.LotAllocs = append([]LotAllocation(nil), res.LotAllocs...)
	return copied, true
}

// LotView returns a copy of a position lot.
func (l *Ledger) LotView(lotID string) (PositionLot, bool) {
	lot, ok := l.lots[lotID]
	if !ok {
		return PositionLot{}, false
	}
	return *lot, true
}

// LotsFor returns copies of an account's lots for a symbol in FIFO order.
func (l *Ledger) LotsFor(accountID, symbol string) []PositionLot {
	out := make([]PositionLot, 0)
	for _, lotID := range l.lotOrder {
		lot := l.lots[lotID]
		if lot.AccountID == accountID && lot.Symbol == symbol {
			out = append(out, *lot)
		}
	}
	return out
}

// GenesisFunding injects initial simulated cash into a participant's account.
func (l *Ledger) GenesisFunding(txID, idem, participantID string, amountCents int64) error {
	if amountCents <= 0 {
		return fmt.Errorf("funding amount must be positive")
	}
	if err := l.EnsureSystemAccounts(); err != nil {
		return err
	}
	if err := l.EnsureParticipant(participantID); err != nil {
		return err
	}
	return l.Post(Transaction{
		ID:             txID,
		Type:           TxGenesisFunding,
		RefType:        "funding",
		RefID:          participantID,
		IdempotencyKey: idem,
		Entries: []Entry{
			{LedgerAccountID: CashIssuerAccountID, Bucket: BucketAvailable, Delta: -amountCents},
			{LedgerAccountID: CashAccountID(participantID), Bucket: BucketAvailable, Delta: amountCents},
		},
	})
}

// InitialAllocation issues sellable inventory to a participant and creates a
// FIFO position lot. The securities issuer account carries the negative
// contra balance (total issued shares are conserved).
func (l *Ledger) InitialAllocation(
	txID, idem, participantID, symbol, lotID string,
	qty int64,
	buyDate, sellableDate Date,
) error {
	if qty <= 0 {
		return fmt.Errorf("allocation qty must be positive")
	}
	if buyDate == "" || sellableDate == "" {
		return fmt.Errorf("buy_date and sellable_date are required")
	}
	if lotID == "" {
		lotID = txID + ":lot:1"
	}
	if _, exists := l.lots[lotID]; exists {
		return fmt.Errorf("duplicate lot id %s", lotID)
	}
	if err := l.EnsureSystemAccounts(); err != nil {
		return err
	}
	if err := l.ensureSecuritiesIssuer(symbol); err != nil {
		return err
	}
	if err := l.EnsureParticipant(participantID, symbol); err != nil {
		return err
	}
	if err := l.Post(Transaction{
		ID:             txID,
		Type:           TxInitialAllocation,
		RefType:        "allocation",
		RefID:          participantID,
		IdempotencyKey: idem,
		Entries: []Entry{
			{LedgerAccountID: SecuritiesIssuerAccountID(symbol), Bucket: BucketAvailable, Delta: -qty},
			{LedgerAccountID: SecurityAccountID(participantID, symbol), Bucket: BucketAvailable, Delta: qty},
		},
	}); err != nil {
		return err
	}
	l.lots[lotID] = &PositionLot{
		ID: lotID, AccountID: participantID, Symbol: symbol, TradeID: txID,
		BuyDate: buyDate, SellableDate: sellableDate, Qty: qty, RemainingQty: qty,
		Unlocked: true, CostPriceCents: 0, CostFeesCents: 0, CostBasisRemaining: 0,
	}
	l.lotOrder = append(l.lotOrder, lotID)
	return nil
}

// ReserveBuy freezes limit-price * qty plus the fee ceiling in cash.
func (l *Ledger) ReserveBuy(
	txID, idem, orderID, accountID, symbol string,
	qty, limitPriceCents int64,
) (*Reservation, error) {
	if _, exists := l.reservations[orderID]; exists {
		return nil, fmt.Errorf("duplicate reservation for order %s", orderID)
	}
	if qty <= 0 || limitPriceCents <= 0 {
		return nil, fmt.Errorf("qty and limit price must be positive")
	}
	reserve, err := BuyReserveCents(qty, limitPriceCents)
	if err != nil {
		return nil, err
	}
	if err := l.EnsureSystemAccounts(); err != nil {
		return nil, err
	}
	if err := l.EnsureParticipant(accountID, symbol); err != nil {
		return nil, err
	}
	if err := l.Post(Transaction{
		ID:             txID,
		Type:           TxFreezeBuy,
		RefType:        "order",
		RefID:          orderID,
		IdempotencyKey: idem,
		Entries: []Entry{
			{LedgerAccountID: CashAccountID(accountID), Bucket: BucketAvailable, Delta: -reserve},
			{LedgerAccountID: CashAccountID(accountID), Bucket: BucketFrozen, Delta: reserve},
		},
	}); err != nil {
		return nil, err
	}
	res := &Reservation{
		OrderID: orderID, AccountID: accountID, Side: SideBuy, Symbol: symbol,
		CashReserved: reserve, CashRemaining: reserve, Status: ReservationHeld,
	}
	l.reservations[orderID] = res
	copied := *res
	return &copied, nil
}

// ReserveSell freezes sellable shares FIFO plus any cash needed when fees
// would exceed the order's worst-case proceeds.
func (l *Ledger) ReserveSell(
	txID, idem, orderID, accountID, symbol string,
	qty, limitPriceCents int64,
	tradeDate Date,
) (*Reservation, error) {
	if _, exists := l.reservations[orderID]; exists {
		return nil, fmt.Errorf("duplicate reservation for order %s", orderID)
	}
	if qty <= 0 || limitPriceCents <= 0 {
		return nil, fmt.Errorf("qty and limit price must be positive")
	}
	if tradeDate == "" {
		return nil, reject(RejectT1, "trade date is required")
	}
	if err := l.EnsureSystemAccounts(); err != nil {
		return nil, err
	}
	if err := l.EnsureParticipant(accountID, symbol); err != nil {
		return nil, err
	}
	need := qty
	allocs := make([]LotAllocation, 0)
	for _, lotID := range l.lotOrder {
		if need == 0 {
			break
		}
		lot := l.lots[lotID]
		if lot.AccountID != accountID || lot.Symbol != symbol || !lot.Unlocked || lot.SellableDate > tradeDate {
			continue
		}
		avail := lot.RemainingQty - lot.FrozenQty
		if avail <= 0 {
			continue
		}
		take := avail
		if take > need {
			take = need
		}
		allocs = append(allocs, LotAllocation{LotID: lotID, Qty: take})
		need -= take
	}
	if need != 0 {
		return nil, reject(RejectInsufficient, fmt.Sprintf("insufficient sellable shares: need %d more", need))
	}
	cashReserve, err := SellFeeCashReserveCents(qty, limitPriceCents)
	if err != nil {
		return nil, err
	}
	entries := []Entry{
		{LedgerAccountID: SecurityAccountID(accountID, symbol), Bucket: BucketAvailable, Delta: -qty},
		{LedgerAccountID: SecurityAccountID(accountID, symbol), Bucket: BucketFrozen, Delta: qty},
	}
	if cashReserve > 0 {
		entries = append(entries,
			Entry{LedgerAccountID: CashAccountID(accountID), Bucket: BucketAvailable, Delta: -cashReserve},
			Entry{LedgerAccountID: CashAccountID(accountID), Bucket: BucketFrozen, Delta: cashReserve},
		)
	}
	if err := l.Post(Transaction{
		ID:             txID,
		Type:           TxFreezeSell,
		RefType:        "order",
		RefID:          orderID,
		IdempotencyKey: idem,
		Entries:        entries,
	}); err != nil {
		return nil, err
	}
	for _, alloc := range allocs {
		l.lots[alloc.LotID].FrozenQty += alloc.Qty
	}
	res := &Reservation{
		OrderID: orderID, AccountID: accountID, Side: SideSell, Symbol: symbol,
		CashReserved: cashReserve, CashRemaining: cashReserve,
		SecurityReserved: qty, SecurityRemaining: qty,
		LotAllocs: allocs, Status: ReservationHeld,
	}
	l.reservations[orderID] = res
	copied := *res
	copied.LotAllocs = append([]LotAllocation(nil), res.LotAllocs...)
	return &copied, nil
}

// SettleTrade atomically settles one trade against both held reservations:
// cash and securities move in a single balanced double-entry transaction;
// buyer gets a locked T+1 lot and seller lots are consumed FIFO.
func (l *Ledger) SettleTrade(txID, idem string, trade TradeFill) (*SettleResult, error) {
	if trade.TradeID == "" || trade.BuyOrderID == "" || trade.SellOrderID == "" ||
		trade.Symbol == "" || trade.BuyerAccountID == "" || trade.SellerAccountID == "" {
		return nil, fmt.Errorf("incomplete trade fill")
	}
	if trade.PriceCents <= 0 || trade.Qty <= 0 {
		return nil, fmt.Errorf("price and qty must be positive")
	}
	if trade.TradeDate == "" || trade.SellableDate == "" {
		return nil, fmt.Errorf("trade_date and sellable_date are required")
	}
	if trade.BuyerAccountID == trade.SellerAccountID {
		return nil, reject(RejectInvalidState, "self-trade is forbidden")
	}
	buyRes, err := l.reservation(trade.BuyOrderID)
	if err != nil {
		return nil, err
	}
	sellRes, err := l.reservation(trade.SellOrderID)
	if err != nil {
		return nil, err
	}
	if buyRes.Status != ReservationHeld || sellRes.Status != ReservationHeld {
		return nil, reject(RejectInvalidState, "reservation is not held")
	}
	if buyRes.Side != SideBuy || sellRes.Side != SideSell || buyRes.Symbol != trade.Symbol || sellRes.Symbol != trade.Symbol {
		return nil, reject(RejectInvalidState, "reservation side/symbol mismatch")
	}
	gross, err := checkedMul(trade.Qty, trade.PriceCents)
	if err != nil {
		return nil, err
	}
	buyNext, buyFees, err := nextOrderFeeState(SideBuy, l.orderFees[trade.BuyOrderID].value(), gross)
	if err != nil {
		return nil, err
	}
	sellNext, sellFees, err := nextOrderFeeState(SideSell, l.orderFees[trade.SellOrderID].value(), gross)
	if err != nil {
		return nil, err
	}
	buyerDebit, err := checkedAdd(gross, buyFees.CommissionCents, buyFees.StampTaxCents)
	if err != nil {
		return nil, err
	}
	sellerCredit, err := checkedAdd(gross, -sellFees.CommissionCents, -sellFees.StampTaxCents)
	if err != nil {
		return nil, err
	}
	feeIncome, err := checkedAdd(buyFees.CommissionCents, buyFees.StampTaxCents,
		sellFees.CommissionCents, sellFees.StampTaxCents)
	if err != nil {
		return nil, err
	}
	if buyerDebit-sellerCredit != feeIncome {
		return nil, fmt.Errorf("internal fee balance mismatch")
	}
	if buyerDebit > buyRes.CashRemaining {
		return nil, reject(RejectInsufficient, "buy reservation cash is insufficient for fill")
	}
	if trade.Qty > sellRes.SecurityRemaining {
		return nil, reject(RejectInsufficient, "sell reservation shares are insufficient for fill")
	}
	sellerDeficit := int64(0)
	if sellerCredit < 0 {
		sellerDeficit = -sellerCredit
	}
	if sellerDeficit > sellRes.CashRemaining {
		return nil, reject(RejectInsufficient, "sell reservation fee cash is insufficient for fill")
	}
	buyerLotID := trade.TradeID + ":buy:" + trade.BuyerAccountID
	if _, exists := l.lots[buyerLotID]; exists {
		return nil, fmt.Errorf("buyer lot %s already exists", buyerLotID)
	}
	entries := make([]Entry, 0, 7)
	entries = append(entries,
		Entry{LedgerAccountID: CashAccountID(trade.BuyerAccountID), Bucket: BucketFrozen, Delta: -buyerDebit},
	)
	if sellerCredit >= 0 {
		if sellerCredit > 0 {
			entries = append(entries,
				Entry{LedgerAccountID: CashAccountID(trade.SellerAccountID), Bucket: BucketAvailable, Delta: sellerCredit},
			)
		}
	} else {
		entries = append(entries,
			Entry{LedgerAccountID: CashAccountID(trade.SellerAccountID), Bucket: BucketFrozen, Delta: -sellerDeficit},
		)
	}
	if feeIncome > 0 {
		entries = append(entries,
			Entry{LedgerAccountID: FeeIncomeAccountID, Bucket: BucketAvailable, Delta: feeIncome},
		)
	}
	entries = append(entries,
		Entry{LedgerAccountID: SecurityAccountID(trade.SellerAccountID, trade.Symbol), Bucket: BucketFrozen, Delta: -trade.Qty},
		Entry{LedgerAccountID: SecurityAccountID(trade.BuyerAccountID, trade.Symbol), Bucket: BucketLocked, Delta: trade.Qty},
	)
	// Pre-validate the FIFO lot consumption plan before posting anything so a
	// bad lot state cannot leave the ledger posted and lots half-updated.
	preRemaining := trade.Qty
	for i := range sellRes.LotAllocs {
		alloc := &sellRes.LotAllocs[i]
		avail := alloc.Qty - alloc.ConsumedQty
		if avail <= 0 {
			continue
		}
		take := avail
		if take > preRemaining {
			take = preRemaining
		}
		lot := l.lots[alloc.LotID]
		if lot == nil || lot.AccountID != trade.SellerAccountID || lot.Symbol != trade.Symbol ||
			lot.FrozenQty < take || lot.RemainingQty < take {
			return nil, fmt.Errorf("lot %s state inconsistent during settlement", alloc.LotID)
		}
		preRemaining -= take
		if preRemaining == 0 {
			break
		}
	}
	if preRemaining != 0 {
		return nil, fmt.Errorf("sell reservation lot allocations short by %d shares", preRemaining)
	}
	if err := l.Post(Transaction{
		ID:             txID,
		Type:           TxSettleTrade,
		RefType:        "trade",
		RefID:          trade.TradeID,
		IdempotencyKey: idem,
		Entries:        entries,
	}); err != nil {
		return nil, err
	}
	// Mutate reservations/lots only after the balanced posting succeeds.
	buyRes.CashRemaining -= buyerDebit
	sellRes.SecurityRemaining -= trade.Qty
	sellRes.CashRemaining -= sellerDeficit
	l.orderFees[trade.BuyOrderID] = &buyNext
	l.orderFees[trade.SellOrderID] = &sellNext
	remainingQty := trade.Qty
	proceedsLeft := sellerCredit
	realizedTotal := int64(0)
	for i := range sellRes.LotAllocs {
		alloc := &sellRes.LotAllocs[i]
		avail := alloc.Qty - alloc.ConsumedQty
		if avail <= 0 || remainingQty == 0 {
			continue
		}
		take := avail
		if take > remainingQty {
			take = remainingQty
		}
		lot := l.lots[alloc.LotID]
		costBasisTake, err := proportional(lot.CostBasisRemaining, take, lot.RemainingQty)
		if err != nil {
			return nil, err
		}
		var proceedsTake int64
		if take == remainingQty {
			proceedsTake = proceedsLeft
		} else {
			proceedsTake, err = proportionalProceeds(sellerCredit, take, trade.Qty)
			if err != nil {
				return nil, err
			}
		}
		proceedsLeft -= proceedsTake
		realized := proceedsTake - costBasisTake
		lot.RemainingQty -= take
		lot.FrozenQty -= take
		lot.CostBasisRemaining -= costBasisTake
		lot.RealizedPnLCents += realized
		alloc.ConsumedQty += take
		realizedTotal += realized
		remainingQty -= take
	}
	if remainingQty != 0 {
		return nil, fmt.Errorf("sell reservation lot allocations short by %d shares", remainingQty)
	}
	lot := &PositionLot{
		ID: buyerLotID, AccountID: trade.BuyerAccountID, Symbol: trade.Symbol, TradeID: trade.TradeID,
		BuyDate: trade.TradeDate, SellableDate: trade.SellableDate, Qty: trade.Qty, RemainingQty: trade.Qty,
		CostPriceCents: trade.PriceCents, CostFeesCents: buyFees.CommissionCents + buyFees.StampTaxCents,
		CostBasisRemaining: buyerDebit, Unlocked: false,
	}
	l.lots[buyerLotID] = lot
	l.lotOrder = append(l.lotOrder, buyerLotID)
	return &SettleResult{
		TradeID: trade.TradeID, PriceCents: trade.PriceCents, Qty: trade.Qty,
		BuyerCashDebit: buyerDebit, SellerCashCredit: sellerCredit,
		BuyerCommission: buyFees.CommissionCents, SellerCommission: sellFees.CommissionCents,
		StampTaxCents: sellFees.StampTaxCents, FeeIncomeCents: feeIncome,
		SellerFeeReserveUsedCents: sellerDeficit,
		BuyerLotID:                buyerLotID, RealizedPnLCents: realizedTotal,
	}, nil
}

// OrderFeeState is an order's cumulative filled notional and fees already
// assessed, used to allocate order-level fees incrementally across fills.
type OrderFeeState struct {
	FilledGrossCents int64
	CommissionCents  int64
	StampTaxCents    int64
}

// AdvanceOrderFees advances an order's cumulative fee state by one fill and
// returns the incremental fees allocated to that fill (SPEC v5.3). The S1c
// settler uses it when rebuilding incremental fees from settled fills.
func AdvanceOrderFees(side Side, prev OrderFeeState, tradeGrossCents int64) (OrderFeeState, Fees, error) {
	if tradeGrossCents <= 0 {
		return OrderFeeState{}, Fees{}, fmt.Errorf("trade gross must be positive")
	}
	cumGross, err := checkedAdd(prev.FilledGrossCents, tradeGrossCents)
	if err != nil {
		return OrderFeeState{}, Fees{}, err
	}
	target, err := orderFeesForGross(side, cumGross)
	if err != nil {
		return OrderFeeState{}, Fees{}, err
	}
	if target.CommissionCents < prev.CommissionCents || target.StampTaxCents < prev.StampTaxCents {
		return OrderFeeState{}, Fees{}, fmt.Errorf("order cumulative fees decreased for %s", side)
	}
	incremental := Fees{
		GrossCents:      tradeGrossCents,
		CommissionCents: target.CommissionCents - prev.CommissionCents,
		StampTaxCents:   target.StampTaxCents - prev.StampTaxCents,
	}
	return OrderFeeState{
		FilledGrossCents: cumGross,
		CommissionCents:  target.CommissionCents,
		StampTaxCents:    target.StampTaxCents,
	}, incremental, nil
}

func nextOrderFeeState(side Side, prev orderFeeState, tradeGrossCents int64) (orderFeeState, Fees, error) {
	next, inc, err := AdvanceOrderFees(side, OrderFeeState{
		FilledGrossCents: prev.FilledGrossCents,
		CommissionCents:  prev.CommissionCents,
		StampTaxCents:    prev.StampTaxCents,
	}, tradeGrossCents)
	if err != nil {
		return orderFeeState{}, Fees{}, err
	}
	return orderFeeState{
		FilledGrossCents: next.FilledGrossCents,
		CommissionCents:  next.CommissionCents,
		StampTaxCents:    next.StampTaxCents,
	}, inc, nil
}

func proportional(total, part, whole int64) (int64, error) {
	if whole <= 0 || part < 0 || part > whole || total < 0 {
		return 0, fmt.Errorf("invalid proportional args total=%d part=%d whole=%d", total, part, whole)
	}
	if part == whole {
		return total, nil
	}
	num, err := checkedMul(total, part)
	if err != nil {
		return 0, err
	}
	return roundHalfUp(num, whole)
}

// proportionalProceeds splits signed net proceeds across consumed lots; the
// last lot receives the remainder so the allocation sums exactly.
func proportionalProceeds(total, part, whole int64) (int64, error) {
	if whole <= 0 || part < 0 || part > whole {
		return 0, fmt.Errorf("invalid proportional args total=%d part=%d whole=%d", total, part, whole)
	}
	if part == whole || total == 0 {
		return total, nil
	}
	negative := total < 0
	absTotal := total
	if negative {
		absTotal = -absTotal
	}
	num, err := checkedMul(absTotal, part)
	if err != nil {
		return 0, err
	}
	share, err := roundHalfUp(num, whole)
	if err != nil {
		return 0, err
	}
	if negative {
		return -share, nil
	}
	return share, nil
}

// ReleaseReservation returns all remaining frozen cash/security to available
// and marks the reservation RELEASED. It is idempotent for released orders.
func (l *Ledger) ReleaseReservation(txID, idem, orderID string) error {
	res, err := l.reservation(orderID)
	if err != nil {
		return err
	}
	if res.Status == ReservationReleased {
		return nil
	}
	entries := make([]Entry, 0, 4)
	if res.CashRemaining > 0 {
		entries = append(entries,
			Entry{LedgerAccountID: CashAccountID(res.AccountID), Bucket: BucketFrozen, Delta: -res.CashRemaining},
			Entry{LedgerAccountID: CashAccountID(res.AccountID), Bucket: BucketAvailable, Delta: res.CashRemaining},
		)
	}
	if res.SecurityRemaining > 0 {
		entries = append(entries,
			Entry{LedgerAccountID: SecurityAccountID(res.AccountID, res.Symbol), Bucket: BucketFrozen, Delta: -res.SecurityRemaining},
			Entry{LedgerAccountID: SecurityAccountID(res.AccountID, res.Symbol), Bucket: BucketAvailable, Delta: res.SecurityRemaining},
		)
	}
	if res.Side == SideSell && res.SecurityRemaining > 0 {
		pre := res.SecurityRemaining
		for i := range res.LotAllocs {
			alloc := &res.LotAllocs[i]
			unconsumed := alloc.Qty - alloc.ConsumedQty
			if unconsumed <= 0 {
				continue
			}
			lot := l.lots[alloc.LotID]
			if lot == nil || lot.FrozenQty < unconsumed {
				return fmt.Errorf("lot %s frozen quantity inconsistent on release", alloc.LotID)
			}
			pre -= unconsumed
		}
		if pre != 0 {
			return fmt.Errorf("release shares remaining %d before lot release", pre)
		}
	}
	if len(entries) > 0 {
		if err := l.Post(Transaction{
			ID:             txID,
			Type:           TxRelease,
			RefType:        "order",
			RefID:          orderID,
			IdempotencyKey: idem,
			Entries:        entries,
		}); err != nil {
			return err
		}
	}
	if res.Side == SideSell && res.SecurityRemaining > 0 {
		for i := range res.LotAllocs {
			alloc := &res.LotAllocs[i]
			unconsumed := alloc.Qty - alloc.ConsumedQty
			if unconsumed > 0 {
				l.lots[alloc.LotID].FrozenQty -= unconsumed
			}
		}
	}
	res.CashRemaining = 0
	res.SecurityRemaining = 0
	res.Status = ReservationReleased
	return nil
}

// UnlockT1 moves shares bought earlier (sellable_date <= tradeDate) from the
// locked bucket to available. Returns the number of unlocked shares.
func (l *Ledger) UnlockT1(txID, idem, accountID, symbol string, tradeDate Date) (int64, error) {
	toUnlock := make([]*PositionLot, 0)
	var total int64
	for _, lotID := range l.lotOrder {
		lot := l.lots[lotID]
		if lot.AccountID != accountID || lot.Symbol != symbol || lot.Unlocked || lot.SellableDate > tradeDate {
			continue
		}
		toUnlock = append(toUnlock, lot)
		total += lot.RemainingQty
	}
	if total == 0 {
		return 0, nil
	}
	if err := l.Post(Transaction{
		ID:             txID,
		Type:           TxUnlockT1,
		RefType:        "t1_unlock",
		RefID:          accountID + ":" + symbol + ":" + string(tradeDate),
		IdempotencyKey: idem,
		Entries: []Entry{
			{LedgerAccountID: SecurityAccountID(accountID, symbol), Bucket: BucketLocked, Delta: -total},
			{LedgerAccountID: SecurityAccountID(accountID, symbol), Bucket: BucketAvailable, Delta: total},
		},
	}); err != nil {
		return 0, err
	}
	for _, lot := range toUnlock {
		lot.Unlocked = true
	}
	return total, nil
}

func (l *Ledger) snapshotAccount(accountID string) BalanceSnapshot {
	snap := BalanceSnapshot{
		BucketAvailable: l.Balance(accountID, BucketAvailable),
		BucketFrozen:    l.Balance(accountID, BucketFrozen),
		BucketLocked:    l.Balance(accountID, BucketLocked),
	}
	return snap
}

// ApplyAdjustment appends a balanced economic correction transaction and
// returns before/after snapshots. It never edits or deletes history.
func (l *Ledger) ApplyAdjustment(
	txID, idem, requestID, actorUserID, targetAccountID, contraAccountID string,
	asset Asset,
	targetBucket, contraBucket Bucket,
	delta int64,
) (*AdjustmentResult, error) {
	if delta == 0 {
		return nil, fmt.Errorf("adjustment delta must be non-zero")
	}
	targetAcc, ok := l.accounts[targetAccountID]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnknownAccount, targetAccountID)
	}
	contraAcc, ok := l.accounts[contraAccountID]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnknownAccount, contraAccountID)
	}
	if targetAcc.Asset != asset || contraAcc.Asset != asset {
		return nil, fmt.Errorf("adjustment asset %s does not match accounts", asset)
	}
	if !targetAcc.AllowedBucket(targetBucket) || !contraAcc.AllowedBucket(contraBucket) {
		return nil, fmt.Errorf("adjustment bucket not allowed")
	}
	beforeTarget := l.snapshotAccount(targetAccountID)
	beforeContra := l.snapshotAccount(contraAccountID)
	if err := l.Post(Transaction{
		ID:                  txID,
		Type:                TxAdjustment,
		RefType:             "adjustment_request",
		RefID:               requestID,
		IdempotencyKey:      idem,
		AdjustmentRequestID: requestID,
		ActorUserID:         actorUserID,
		Entries: []Entry{
			{LedgerAccountID: targetAccountID, Bucket: targetBucket, Delta: delta},
			{LedgerAccountID: contraAccountID, Bucket: contraBucket, Delta: -delta},
		},
	}); err != nil {
		return nil, err
	}
	return &AdjustmentResult{
		RequestID:    requestID,
		TargetBefore: beforeTarget, TargetAfter: l.snapshotAccount(targetAccountID),
		ContraBefore: beforeContra, ContraAfter: l.snapshotAccount(contraAccountID),
		Delta: delta,
	}, nil
}
