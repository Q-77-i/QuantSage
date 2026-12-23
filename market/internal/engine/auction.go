package engine

import (
	"sort"

	"quantsage/market/internal/domain"
)

// AuctionOrder is the pure input to ComputeAuctionPrice.
type AuctionOrder struct {
	OrderID     string
	AccountID   string
	Side        domain.Side
	PriceCents  int64
	Qty         int64
	PrioritySeq int64
}

// ComputeAuctionPrice implements the SPEC v5.3 call-auction rule:
//
//	candidate prices = distinct limit prices of orders in the book (ascending)
//	B(P) = sum of buy qty with price >= P
//	S(P) = sum of sell qty with price <= P
//	V(P) = min(B(P), S(P)); imbalance(P) = |B(P) - S(P)|
//
// Pick max V(P), then min imbalance, then min |P - reference|, then the lower
// price. Returns ok=false when there is no executable volume (V=0).
func ComputeAuctionPrice(orders []AuctionOrder, referenceCents int64) (priceCents int64, volume int64, ok bool) {
	if referenceCents <= 0 || len(orders) == 0 {
		return 0, 0, false
	}
	buyAt := make(map[int64]int64)
	sellAt := make(map[int64]int64)
	candidateSet := make(map[int64]struct{})
	var totalBuy int64
	for _, o := range orders {
		if o.Qty <= 0 || o.PriceCents <= 0 || !o.Side.Valid() {
			continue
		}
		candidateSet[o.PriceCents] = struct{}{}
		if o.Side == domain.SideBuy {
			buyAt[o.PriceCents] += o.Qty
			totalBuy += o.Qty
		} else {
			sellAt[o.PriceCents] += o.Qty
		}
	}
	if len(candidateSet) == 0 {
		return 0, 0, false
	}
	candidates := make([]int64, 0, len(candidateSet))
	for p := range candidateSet {
		candidates = append(candidates, p)
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i] < candidates[j] })

	var buyLess, sellLeq int64
	var bestPrice, bestVolume, bestImbalance, bestRefDiff int64
	found := false
	for _, p := range candidates {
		sellLeq += sellAt[p]
		buyGe := totalBuy - buyLess
		vol := buyGe
		if sellLeq < vol {
			vol = sellLeq
		}
		imbalance := absInt64(buyGe - sellLeq)
		refDiff := absInt64(p - referenceCents)
		better := false
		if !found || vol > bestVolume {
			better = true
		} else if vol == bestVolume {
			if imbalance < bestImbalance {
				better = true
			} else if imbalance == bestImbalance {
				if refDiff < bestRefDiff {
					better = true
				} else if refDiff == bestRefDiff && p < bestPrice {
					better = true
				}
			}
		}
		if better {
			bestPrice = p
			bestVolume = vol
			bestImbalance = imbalance
			bestRefDiff = refDiff
			found = true
		}
		buyLess += buyAt[p]
	}
	if !found || bestVolume == 0 {
		return 0, 0, false
	}
	return bestPrice, bestVolume, true
}

func absInt64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}
