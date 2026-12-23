package domain

import (
	"fmt"
	"math"
	"math/big"
	"strconv"
)

// SampleSufficient implements the S0-frozen normalized-return sample rule:
// active_days >= 5 and active_days >= 10% of season trading days.
func SampleSufficient(activeDays, seasonDays int) bool {
	if activeDays <= 0 || seasonDays <= 0 {
		return false
	}
	return activeDays >= MinActiveDays &&
		int64(activeDays)*MinActiveRatioDenominator >= int64(seasonDays)*MinActiveRatioNumerator
}

// AbsoluteReturnCents returns (equity-initial)/initial as a decimal string
// with 8 fractional digits (no annualization; actual entry date only).
func AbsoluteReturnCents(initialCapitalCents, equityCents int64) (string, error) {
	if initialCapitalCents <= 0 {
		return "", fmt.Errorf("initial capital must be positive")
	}
	// big.Rat avoids float rounding on money-derived ratios.
	diff := big.NewRat(equityCents-initialCapitalCents, initialCapitalCents)
	return diff.FloatString(8), nil
}

// NormalizedReturn computes (prod(1+r_t))^(season_days/active_days)-1 as a
// decimal string with 10 fractional digits. A nil result means no active
// trading days yet (normalized return undefined). cumulativeReturn is a
// decimal string such as "0.10" (the account's actual cumulative return).
func NormalizedReturn(activeDays, seasonDays int, cumulativeReturn string) (*string, error) {
	if activeDays < 0 || seasonDays < 0 {
		return nil, fmt.Errorf("active/season days must be non-negative")
	}
	if activeDays == 0 {
		return nil, nil
	}
	if seasonDays == 0 {
		return nil, fmt.Errorf("season_days must be positive when active_days > 0")
	}
	base, ok := new(big.Rat).SetString(cumulativeReturn)
	if !ok {
		return nil, fmt.Errorf("invalid cumulative return %q", cumulativeReturn)
	}
	growth := new(big.Rat).Add(big.NewRat(1, 1), base)
	if growth.Sign() < 0 {
		return nil, fmt.Errorf("growth factor must be non-negative")
	}
	var formatted string
	if seasonDays%activeDays == 0 {
		exp := seasonDays / activeDays
		result := ratPow(growth, exp)
		result.Sub(result, big.NewRat(1, 1))
		formatted = result.FloatString(10)
	} else {
		// Fractional exponent: use float64 fallback, formatting to 10 places.
		// Golden vectors use integer exponents; this path is for general display.
		g, _ := growth.Float64()
		value := math.Pow(g, float64(seasonDays)/float64(activeDays)) - 1
		formatted = strconv.FormatFloat(value, 'f', 10, 64)
	}
	return &formatted, nil
}

func ratPow(base *big.Rat, exp int) *big.Rat {
	result := big.NewRat(1, 1)
	for i := 0; i < exp; i++ {
		result.Mul(result, base)
	}
	return result
}
