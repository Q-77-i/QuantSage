package engine

import (
	"math/rand"
	"testing"

	"quantsage/market/internal/domain"
)

func TestComputeAuctionPrice(t *testing.T) {
	t.Run("max volume and lower tie break", func(t *testing.T) {
		orders := []AuctionOrder{
			{OrderID: "b1", AccountID: "u1", Side: domain.SideBuy, PriceCents: 1050, Qty: 100, PrioritySeq: 1},
			{OrderID: "b2", AccountID: "u2", Side: domain.SideBuy, PriceCents: 1020, Qty: 200, PrioritySeq: 2},
			{OrderID: "s1", AccountID: "u3", Side: domain.SideSell, PriceCents: 1000, Qty: 150, PrioritySeq: 3},
			{OrderID: "s2", AccountID: "u4", Side: domain.SideSell, PriceCents: 1030, Qty: 100, PrioritySeq: 4},
		}
		price, volume, ok := ComputeAuctionPrice(orders, 1000)
		if !ok || price != 1000 || volume != 150 {
			t.Fatalf("got price=%d volume=%d ok=%v", price, volume, ok)
		}
	})
	t.Run("min imbalance wins over reference distance", func(t *testing.T) {
		orders := []AuctionOrder{
			{OrderID: "b1", Side: domain.SideBuy, PriceCents: 1010, Qty: 200, PrioritySeq: 1},
			{OrderID: "b2", Side: domain.SideBuy, PriceCents: 1000, Qty: 100, PrioritySeq: 2},
			{OrderID: "s1", Side: domain.SideSell, PriceCents: 1000, Qty: 200, PrioritySeq: 3},
		}
		// Both 1000 and 1010 carry volume 200; at 1010 B=S=200 (imbalance 0)
		// versus 1000 B=300, S=200 (imbalance 100).
		price, volume, ok := ComputeAuctionPrice(orders, 1000)
		if !ok || price != 1010 || volume != 200 {
			t.Fatalf("got price=%d volume=%d ok=%v", price, volume, ok)
		}
	})
	t.Run("closest to reference then lower price", func(t *testing.T) {
		orders := []AuctionOrder{
			{OrderID: "b1", Side: domain.SideBuy, PriceCents: 1030, Qty: 100, PrioritySeq: 1},
			{OrderID: "s1", Side: domain.SideSell, PriceCents: 1000, Qty: 100, PrioritySeq: 2},
		}
		price, volume, ok := ComputeAuctionPrice(orders, 1010)
		if !ok || price != 1000 || volume != 100 {
			t.Fatalf("ref 1010: got price=%d volume=%d ok=%v", price, volume, ok)
		}
		price, volume, ok = ComputeAuctionPrice(orders, 1020)
		if !ok || price != 1030 || volume != 100 {
			t.Fatalf("ref 1020: got price=%d volume=%d ok=%v", price, volume, ok)
		}
		price, volume, ok = ComputeAuctionPrice(orders, 1015)
		if !ok || price != 1000 || volume != 100 {
			t.Fatalf("ref 1015 tie: got price=%d volume=%d ok=%v", price, volume, ok)
		}
	})
	t.Run("no executable volume", func(t *testing.T) {
		orders := []AuctionOrder{
			{OrderID: "b1", Side: domain.SideBuy, PriceCents: 990, Qty: 100, PrioritySeq: 1},
			{OrderID: "s1", Side: domain.SideSell, PriceCents: 1000, Qty: 100, PrioritySeq: 2},
		}
		if price, volume, ok := ComputeAuctionPrice(orders, 1000); ok || price != 0 || volume != 0 {
			t.Fatalf("got price=%d volume=%d ok=%v", price, volume, ok)
		}
		if _, _, ok := ComputeAuctionPrice(nil, 1000); ok {
			t.Fatal("empty book must not have a clearing price")
		}
		if _, _, ok := ComputeAuctionPrice(orders, 0); ok {
			t.Fatal("non-positive reference must not produce a clearing price")
		}
	})
}

// TestComputeAuctionPriceMatchesBruteForce cross-checks the optimized
// two-pointer implementation against the literal SPEC definition over random
// small books.
func TestComputeAuctionPriceMatchesBruteForce(t *testing.T) {
	rng := rand.New(rand.NewSource(20261224))
	for iter := 0; iter < 300; iter++ {
		n := 1 + rng.Intn(12)
		orders := make([]AuctionOrder, 0, n)
		for i := 0; i < n; i++ {
			side := domain.SideBuy
			if rng.Intn(2) == 0 {
				side = domain.SideSell
			}
			orders = append(orders, AuctionOrder{
				OrderID: "o", Side: side,
				PriceCents:  int64(950 + rng.Intn(101)),
				Qty:         int64(100 * (1 + rng.Intn(5))),
				PrioritySeq: int64(i + 1),
			})
		}
		reference := int64(950 + rng.Intn(101))
		gotPrice, gotVolume, gotOK := ComputeAuctionPrice(orders, reference)

		candidateSet := map[int64]bool{}
		for _, o := range orders {
			candidateSet[o.PriceCents] = true
		}
		var bestPrice, bestVolume, bestImbalance, bestRefDiff int64
		found := false
		for p := range candidateSet {
			var buyGe, sellLeq int64
			for _, o := range orders {
				if o.Side == domain.SideBuy && o.PriceCents >= p {
					buyGe += o.Qty
				}
				if o.Side == domain.SideSell && o.PriceCents <= p {
					sellLeq += o.Qty
				}
			}
			vol := buyGe
			if sellLeq < vol {
				vol = sellLeq
			}
			imb := absInt64(buyGe - sellLeq)
			diff := absInt64(p - reference)
			better := false
			if !found || vol > bestVolume {
				better = true
			} else if vol == bestVolume {
				if imb < bestImbalance {
					better = true
				} else if imb == bestImbalance {
					if diff < bestRefDiff {
						better = true
					} else if diff == bestRefDiff && p < bestPrice {
						better = true
					}
				}
			}
			if better {
				bestPrice, bestVolume, bestImbalance, bestRefDiff = p, vol, imb, diff
				found = true
			}
		}
		wantOK := found && bestVolume > 0
		if gotOK != wantOK {
			t.Fatalf("iter %d ok=%v want %v", iter, gotOK, wantOK)
		}
		if wantOK && (gotPrice != bestPrice || gotVolume != bestVolume) {
			t.Fatalf("iter %d got price=%d volume=%d want price=%d volume=%d orders=%+v ref=%d",
				iter, gotPrice, gotVolume, bestPrice, bestVolume, orders, reference)
		}
	}
}
