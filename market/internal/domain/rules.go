package domain

import (
	"errors"
	"fmt"
	"math"
)

var (
	ErrSymbolDisabled = errors.New("symbol disabled: unknown board or invalid previous close")
	ErrOverflow       = errors.New("amount overflow")
)

const (
	commissionRateNum  int64 = 25
	commissionRateDen  int64 = 100000
	commissionMinCents int64 = 500
	stampTaxRateNum    int64 = 5
	stampTaxRateDen    int64 = 10000
)

// Fees is the integer-cent fee breakdown of one order fill.
type Fees struct {
	GrossCents      int64
	CommissionCents int64
	StampTaxCents   int64
}

// ReservationCents is the cash to freeze for a buy order at its limit price.
func (f Fees) BuyReserveCents() int64 {
	return f.GrossCents + f.CommissionCents + f.StampTaxCents
}

// NetProceedsCents is what a seller receives for a fill.
func (f Fees) NetProceedsCents() int64 {
	return f.GrossCents - f.CommissionCents - f.StampTaxCents
}

func checkedMul(a, b int64) (int64, error) {
	if a < 0 || b < 0 {
		return 0, fmt.Errorf("negative operand in mul: %d * %d", a, b)
	}
	if a != 0 && b > math.MaxInt64/a {
		return 0, ErrOverflow
	}
	return a * b, nil
}

func checkedAdd(values ...int64) (int64, error) {
	var sum int64
	for _, v := range values {
		if v > 0 && sum > math.MaxInt64-v {
			return 0, ErrOverflow
		}
		if v < 0 && sum < math.MinInt64-v {
			return 0, ErrOverflow
		}
		sum += v
	}
	return sum, nil
}

// roundHalfUp divides non-negative num by positive den, rounding half away
// from zero to the nearest integer (the A-share cent rounding rule).
func roundHalfUp(num, den int64) (int64, error) {
	if num < 0 || den <= 0 {
		return 0, fmt.Errorf("roundHalfUp: invalid operands %d/%d", num, den)
	}
	offset, err := checkedAdd(num, den/2)
	if err != nil {
		return 0, err
	}
	return offset / den, nil
}

// ComputeFees computes commission and stamp tax in integer cents using the
// existing QuantSage CostModel rates (commission 2.5 bps min 5 CNY, stamp
// 0.05% on sells), each rounded half-up independently.
func ComputeFees(side Side, qty, priceCents int64) (Fees, error) {
	if !side.Valid() {
		return Fees{}, fmt.Errorf("invalid side %q", side)
	}
	if qty < 0 || priceCents < 0 {
		return Fees{}, fmt.Errorf("qty/price must be non-negative: %d/%d", qty, priceCents)
	}
	if qty == 0 {
		return Fees{}, nil
	}
	gross, err := checkedMul(qty, priceCents)
	if err != nil {
		return Fees{}, err
	}
	commissionNum, err := checkedMul(gross, commissionRateNum)
	if err != nil {
		return Fees{}, err
	}
	commission, err := roundHalfUp(commissionNum, commissionRateDen)
	if err != nil {
		return Fees{}, err
	}
	if commission < commissionMinCents {
		commission = commissionMinCents
	}
	var stamp int64
	if side == SideSell {
		stampNum, err := checkedMul(gross, stampTaxRateNum)
		if err != nil {
			return Fees{}, err
		}
		stamp, err = roundHalfUp(stampNum, stampTaxRateDen)
		if err != nil {
			return Fees{}, err
		}
	}
	return Fees{GrossCents: gross, CommissionCents: commission, StampTaxCents: stamp}, nil
}

// orderFeesForGross computes the order-level cumulative fees for a given
// cumulative filled notional (SPEC v5.3: minimum commission applies once per
// order; stamp tax is assessed on cumulative sell notional).
func orderFeesForGross(side Side, grossCents int64) (Fees, error) {
	if !side.Valid() {
		return Fees{}, fmt.Errorf("invalid side %q", side)
	}
	if grossCents < 0 {
		return Fees{}, fmt.Errorf("gross must be non-negative: %d", grossCents)
	}
	if grossCents == 0 {
		return Fees{}, nil
	}
	commissionNum, err := checkedMul(grossCents, commissionRateNum)
	if err != nil {
		return Fees{}, err
	}
	commission, err := roundHalfUp(commissionNum, commissionRateDen)
	if err != nil {
		return Fees{}, err
	}
	if commission < commissionMinCents {
		commission = commissionMinCents
	}
	var stamp int64
	if side == SideSell {
		stampNum, err := checkedMul(grossCents, stampTaxRateNum)
		if err != nil {
			return Fees{}, err
		}
		stamp, err = roundHalfUp(stampNum, stampTaxRateDen)
		if err != nil {
			return Fees{}, err
		}
	}
	return Fees{GrossCents: grossCents, CommissionCents: commission, StampTaxCents: stamp}, nil
}

// BuyReserveCents returns the cash reserve for a buy at the given limit (or
// market-order cap) price.
func BuyReserveCents(qty, priceCents int64) (int64, error) {
	fees, err := ComputeFees(SideBuy, qty, priceCents)
	if err != nil {
		return 0, err
	}
	return fees.BuyReserveCents(), nil
}

// SellFeeCashReserveCents returns the extra cash to freeze when fees could
// exceed a sell order's worst-case proceeds. Under order-level cumulative fees
// (SPEC v5.3) the largest shortfall occurs on the smallest possible fill
// (one lot, or the whole order if smaller) at the limit price.
func SellFeeCashReserveCents(qty, priceCents int64) (int64, error) {
	prefixQty := qty
	if prefixQty > LotSize {
		prefixQty = LotSize
	}
	fees, err := ComputeFees(SideSell, prefixQty, priceCents)
	if err != nil {
		return 0, err
	}
	net := fees.NetProceedsCents()
	if net >= 0 {
		return 0, nil
	}
	return -net, nil
}

// LimitBand is the daily price-limit interval in integer cents.
type LimitBand struct {
	UpCents   int64
	DownCents int64
}

// boardLimitBps returns the daily price-limit width in basis points for the
// board inferred from the six-digit symbol prefix. Mirrors the existing
// backend/app/backtest/a_share_rules.py mapping (main 10%, growth/STAR 20%,
// BSE 30%); ST on the main board stays 10% per the existing implementation.
func boardLimitBps(symbol string) (int, bool) {
	if len(symbol) != 6 {
		return 0, false
	}
	for i := 0; i < len(symbol); i++ {
		if symbol[i] < '0' || symbol[i] > '9' {
			return 0, false
		}
	}
	switch symbol[:3] {
	case "000", "001", "002", "003", "600", "601", "603", "605":
		return 1000, true
	case "300", "301", "302", "688", "689":
		return 2000, true
	case "920":
		return 3000, true
	default:
		return 0, false
	}
}

// LimitPctBps returns the price-limit width in basis points (1000 = 10%).
func LimitPctBps(symbol string, isST bool) (int, bool) {
	bps, ok := boardLimitBps(symbol)
	if !ok {
		return 0, false
	}
	if isST && bps == 1000 {
		// Existing a_share_rules._ST_MAIN_BOARD is 0.10 (same as main board).
		return 1000, true
	}
	return bps, true
}

// LimitPct returns the price-limit fraction (e.g. 0.1) for golden-vector
// parity and display.
func LimitPct(symbol string, isST bool) (float64, bool) {
	bps, ok := LimitPctBps(symbol, isST)
	if !ok {
		return 0, false
	}
	return float64(bps) / 10000, true
}

// ValidateSymbol enforces the S0 fail-closed listing rule: a tradable symbol
// must map to a known board and have a positive previous close.
func ValidateSymbol(symbol string, isST bool, prevCloseCents int64) error {
	if _, ok := LimitPctBps(symbol, isST); !ok {
		return reject(RejectSymbolDisabled, fmt.Sprintf("unknown board for %s", symbol))
	}
	if prevCloseCents <= 0 {
		return reject(RejectSymbolDisabled, fmt.Sprintf("non-positive prev_close for %s", symbol))
	}
	return nil
}

// LimitBandFor computes the day's up/down price limits in cents from the
// previous close, rounding each side half-up to the cent.
func LimitBandFor(symbol string, isST bool, prevCloseCents int64) (LimitBand, error) {
	bps, ok := LimitPctBps(symbol, isST)
	if !ok {
		return LimitBand{}, reject(RejectSymbolDisabled, fmt.Sprintf("unknown board for %s", symbol))
	}
	if prevCloseCents <= 0 {
		return LimitBand{}, reject(RejectSymbolDisabled, fmt.Sprintf("non-positive prev_close for %s", symbol))
	}
	upNum, err := checkedMul(prevCloseCents, 10000+int64(bps))
	if err != nil {
		return LimitBand{}, err
	}
	up, err := roundHalfUp(upNum, 10000)
	if err != nil {
		return LimitBand{}, err
	}
	downNum, err := checkedMul(prevCloseCents, 10000-int64(bps))
	if err != nil {
		return LimitBand{}, err
	}
	down, err := roundHalfUp(downNum, 10000)
	if err != nil {
		return LimitBand{}, err
	}
	return LimitBand{UpCents: up, DownCents: down}, nil
}

// PriceWithinBand reports whether priceCents is within the daily limit band.
func PriceWithinBand(priceCents int64, band LimitBand) bool {
	return priceCents >= band.DownCents && priceCents <= band.UpCents
}

// ValidateOrderQty enforces the first-version lot rule: positive quantity in
// whole 100-share lots for both sides (positions always originate from lots;
// corporate actions are out of scope in v1).
func ValidateOrderQty(side Side, qty int64) error {
	if !side.Valid() {
		return reject(RejectInvalidOrder, "invalid side")
	}
	if qty <= 0 || qty%LotSize != 0 {
		return reject(RejectLot, fmt.Sprintf("qty %d must be a positive multiple of %d", qty, LotSize))
	}
	return nil
}

// ValidateSellable enforces T+1: a position lot bought earlier (sellableDate)
// can only be sold on or after its sellable date.
func ValidateSellable(sellableDate, sellDate Date) error {
	if sellableDate == "" || sellDate == "" {
		return reject(RejectInvalidOrder, "sellable date and sell date are required")
	}
	if sellDate < sellableDate {
		return reject(RejectT1, fmt.Sprintf("sell date %s before sellable date %s", sellDate, sellableDate))
	}
	return nil
}

// NextSellableDate is supplied by the trading calendar in production tests;
// this helper documents the T+1 contract for callers with a known next
// session date.
func NextSellableDate(tradeDate Date, nextSession Date) (Date, error) {
	if tradeDate == "" || nextSession == "" || nextSession <= tradeDate {
		return "", fmt.Errorf("invalid next session date %q after %q", nextSession, tradeDate)
	}
	return nextSession, nil
}
