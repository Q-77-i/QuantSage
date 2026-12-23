package marketpg

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"quantsage/market/internal/domain"
	"quantsage/market/internal/engine"
)

func TestRandomConcurrentIntakeEngineSettlerReconciles(t *testing.T) {
	ctx := context.Background()
	pool := newTestDB(t)
	svc := NewService(pool)
	const tradeDate = "2026-12-24"
	marketID, err := svc.CreateMarket(ctx, CreateMarketRequest{
		Name: "random concurrent market", SeasonNo: 1, Phase: engine.PhasePreOpen,
		StartDate: tradeDate, EndDate: "2027-02-18", TradeDate: tradeDate,
	})
	if err != nil {
		t.Fatalf("CreateMarket: %v", err)
	}
	type symDef struct {
		symbol              string
		prevClose, up, down int64
	}
	syms := []symDef{
		{"600519", 1000, 1100, 900},
		{"300750", 2000, 2400, 1600},
	}
	for _, sd := range syms {
		if err := svc.AddSymbol(ctx, AddSymbolRequest{
			MarketID: marketID, Symbol: sd.symbol, ShardID: 0,
			PrevCloseCents: sd.prevClose, LimitUpCents: sd.up, LimitDownCents: sd.down,
			IssuedShares: 10_000_000, FloatShares: 10_000_000,
		}); err != nil {
			t.Fatalf("AddSymbol %s: %v", sd.symbol, err)
		}
	}
	const accountCount = 6
	accounts := make([]string, 0, accountCount)
	for i := 0; i < accountCount; i++ {
		uid := insertTestUser(t, ctx, svc, fmt.Sprintf("conc%d@example.com", i))
		acc, err := svc.OpenAccount(ctx, OpenAccountRequest{
			MarketID: marketID, OwnerType: "user", OwnerID: fmt.Sprintf("conc-%d", i), UserID: &uid,
			EntryTradeDate: tradeDate, InitialCapital: 100_000_000,
		})
		if err != nil {
			t.Fatalf("OpenAccount %d: %v", i, err)
		}
		for _, sd := range syms {
			if _, err := svc.IssueInitialShares(ctx, IssueInitialSharesRequest{
				MarketID: marketID, AccountID: acc, Symbol: sd.symbol, Qty: 100_000,
				BuyDate: tradeDate, SellableDate: tradeDate,
			}); err != nil {
				t.Fatalf("IssueInitialShares %d/%s: %v", i, sd.symbol, err)
			}
		}
		accounts = append(accounts, acc)
	}
	mustSetPhase(t, ctx, svc, marketID, engine.PhaseContinuous)
	host := startHost(t, svc, marketID, "leader-concurrent", 50)
	settler := NewSettler(svc.Pool)
	drainPipeline(t, ctx, host, settler)

	runCtx, stopRunners := context.WithCancel(ctx)
	errCh := make(chan error, 8)
	var runnerWG sync.WaitGroup
	runnerWG.Add(2)
	go func() {
		defer runnerWG.Done()
		for {
			select {
			case <-runCtx.Done():
				return
			default:
			}
			n, err := host.ProcessAll(runCtx, 0)
			if err != nil && !errors.Is(err, context.Canceled) {
				errCh <- fmt.Errorf("engine runner: %w", err)
				return
			}
			if n == 0 {
				time.Sleep(2 * time.Millisecond)
			}
		}
	}()
	go func() {
		defer runnerWG.Done()
		for {
			select {
			case <-runCtx.Done():
				return
			default:
			}
			n, err := settler.ProcessAll(runCtx)
			if err != nil && !errors.Is(err, context.Canceled) {
				errCh <- fmt.Errorf("settler runner: %w", err)
				return
			}
			if n == 0 {
				time.Sleep(2 * time.Millisecond)
			}
		}
	}()

	var accepted int64
	var workerWG sync.WaitGroup
	for w := 0; w < 4; w++ {
		workerWG.Add(1)
		go func(worker int) {
			defer workerWG.Done()
			rng := rand.New(rand.NewSource(int64(1000 + worker)))
			known := make([]string, 0, 100)
			for i := 0; i < 80; i++ {
				sd := syms[rng.Intn(len(syms))]
				account := accounts[rng.Intn(len(accounts))]
				side := domain.SideBuy
				if rng.Intn(2) == 0 {
					side = domain.SideSell
				}
				qty := int64(100 * (1 + rng.Intn(4)))
				var orderType domain.OrderType
				var tif domain.TIF
				var price int64
				if rng.Intn(100) < 5 {
					orderType = domain.OrderTypeMarket
					tif = domain.TIFIOC
					price = 0
				} else {
					orderType = domain.OrderTypeLimit
					tif = domain.TIFDay
					if rng.Intn(100) < 15 {
						tif = domain.TIFIOC
					}
					price = sd.prevClose + int64(rng.Intn(61)-30)
					if price < sd.down {
						price = sd.down
					}
					if price > sd.up {
						price = sd.up
					}
				}
				view, err := svc.SubmitOrder(ctx, SubmitOrderRequest{
					MarketID: marketID, AccountID: account,
					ClientOrderID: fmt.Sprintf("w%d-o%04d", worker, i),
					Symbol:        sd.symbol, Side: side, OrderType: orderType, TIF: tif,
					PriceCents: price, Qty: qty,
				})
				if err != nil {
					errCh <- fmt.Errorf("worker %d submit %d: %w", worker, i, err)
					return
				}
				if view.Status == domain.StatusQueued {
					atomic.AddInt64(&accepted, 1)
					known = append(known, view.ID)
				}
				if len(known) > 0 && rng.Intn(100) < 18 {
					orderID := known[rng.Intn(len(known))]
					if _, err := svc.RequestCancel(ctx, marketID, account, orderID); err != nil &&
						!errors.Is(err, ErrNotCancelable) && !errors.Is(err, ErrNotFound) {
						// A cancel can race with another account's order? Orders are
						// owned by the submitting account, so only terminal/not found
						// errors are expected.
						errCh <- fmt.Errorf("worker %d cancel %s: %w", worker, orderID, err)
						return
					}
				}
			}
		}(w)
	}
	workerWG.Wait()
	stopRunners()
	runnerWG.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			t.Fatalf("concurrent pipeline error: %v", err)
		}
	}
	drainPipeline(t, ctx, host, settler)

	if atomic.LoadInt64(&accepted) == 0 {
		t.Fatal("no accepted orders in concurrent run")
	}
	var ordersCount, tradesCount, fillCount, tasksCount, doneTasks int
	if err := svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.orders`).Scan(&ordersCount); err != nil {
		t.Fatal(err)
	}
	if err := svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.trades`).Scan(&tradesCount); err != nil {
		t.Fatal(err)
	}
	if err := svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.order_fills`).Scan(&fillCount); err != nil {
		t.Fatal(err)
	}
	if err := svc.Pool.QueryRow(ctx, `
		SELECT COUNT(*), COUNT(*) FILTER (WHERE status='done') FROM market.settlement_tasks`).Scan(&tasksCount, &doneTasks); err != nil {
		t.Fatal(err)
	}
	t.Logf("concurrent run: orders=%d trades=%d fills=%d tasks=%d done=%d accepted=%d",
		ordersCount, tradesCount, fillCount, tasksCount, doneTasks, atomic.LoadInt64(&accepted))
	if tradesCount == 0 {
		t.Fatal("expected trades in concurrent run")
	}
	if fillCount != tradesCount*2 {
		t.Fatalf("fills=%d want %d", fillCount, tradesCount*2)
	}
	if doneTasks != tasksCount {
		t.Fatalf("done tasks=%d != %d", doneTasks, tasksCount)
	}
	var orderIDs []string
	orderRows, err := svc.Pool.Query(ctx, `SELECT id::text FROM market.orders`)
	if err != nil {
		t.Fatal(err)
	}
	for orderRows.Next() {
		var id string
		if err := orderRows.Scan(&id); err != nil {
			orderRows.Close()
			t.Fatal(err)
		}
		orderIDs = append(orderIDs, id)
	}
	orderRows.Close()
	for _, id := range orderIDs {
		assertOrderEventChainLegal(t, ctx, svc, id)
	}
	assertReconciles(t, ctx, svc, marketID)

	// Close the market: all remaining orders expire/release, then reconcile I13.
	mustSetPhase(t, ctx, svc, marketID, engine.PhaseClosed)
	drainPipeline(t, ctx, host, settler)
	assertReconciles(t, ctx, svc, marketID)
	var nonTerminal, heldReservations, pendingTasks int
	if err := svc.Pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.orders WHERE status NOT IN ('FILLED','CANCELLED','EXPIRED','REJECTED')`).Scan(&nonTerminal); err != nil {
		t.Fatal(err)
	}
	if err := svc.Pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.reservations WHERE status='held'`).Scan(&heldReservations); err != nil {
		t.Fatal(err)
	}
	if err := svc.Pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.settlement_tasks WHERE status <> 'done'`).Scan(&pendingTasks); err != nil {
		t.Fatal(err)
	}
	if nonTerminal != 0 || heldReservations != 0 || pendingTasks != 0 {
		t.Fatalf("close completeness: nonTerminal=%d heldReservations=%d pendingTasks=%d",
			nonTerminal, heldReservations, pendingTasks)
	}
}
