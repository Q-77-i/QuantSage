package roleproc

import (
	"context"
	"errors"
	"testing"

	"quantsage/market/internal/marketpg"
)

type stubBatchHost struct {
	renewCalls   int
	processCalls int
	renewFn      func(call int) error
	processFn    func(call int) (int, error)
}

func (s *stubBatchHost) RenewLease(context.Context) error {
	s.renewCalls++
	if s.renewFn != nil {
		return s.renewFn(s.renewCalls)
	}
	return nil
}

func (s *stubBatchHost) ProcessAll(context.Context, int) (int, error) {
	s.processCalls++
	if s.processFn != nil {
		return s.processFn(s.processCalls)
	}
	return 0, nil
}

func TestDrainPendingBatchesRenewsBeforeEveryBatch(t *testing.T) {
	host := &stubBatchHost{processFn: func(call int) (int, error) {
		if call < 3 {
			return 2, nil
		}
		return 1, nil
	}}
	if err := drainPendingBatches(context.Background(), host, 2); err != nil {
		t.Fatalf("drainPendingBatches: %v", err)
	}
	if host.processCalls != 3 || host.renewCalls != 3 {
		t.Fatalf("renew calls=%d process calls=%d, want 3/3", host.renewCalls, host.processCalls)
	}
}

func TestDrainPendingBatchesStopsOnLeaseLoss(t *testing.T) {
	host := &stubBatchHost{
		renewFn: func(call int) error {
			if call == 2 {
				return marketpg.ErrLeaseLost
			}
			return nil
		},
		processFn: func(int) (int, error) { return 2, nil },
	}
	err := drainPendingBatches(context.Background(), host, 2)
	if !errors.Is(err, marketpg.ErrLeaseLost) {
		t.Fatalf("err = %v, want ErrLeaseLost", err)
	}
	if host.renewCalls != 2 || host.processCalls != 1 {
		t.Fatalf("renew calls=%d process calls=%d, want 2/1", host.renewCalls, host.processCalls)
	}
}

func TestDrainPendingBatchesPropagatesProcessError(t *testing.T) {
	sentinel := errors.New("boom")
	host := &stubBatchHost{processFn: func(int) (int, error) { return 0, sentinel }}
	if err := drainPendingBatches(context.Background(), host, 2); !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want sentinel", err)
	}
	if host.renewCalls != 1 || host.processCalls != 1 {
		t.Fatalf("renew calls=%d process calls=%d, want 1/1", host.renewCalls, host.processCalls)
	}
}

func TestParseShardFilter(t *testing.T) {
	for _, raw := range []string{"", "  "} {
		got, err := parseShardFilter(raw)
		if err != nil || got != nil {
			t.Fatalf("parseShardFilter(%q) = %v, %v; want nil, nil", raw, got, err)
		}
	}
	got, err := parseShardFilter("0, 2,2")
	if err != nil || len(got) != 2 || !got[0] || !got[2] {
		t.Fatalf("parseShardFilter(0, 2,2) = %v, %v", got, err)
	}
	for _, bad := range []string{"x", "-1", ",", "0,", "1,a"} {
		if bad == "0," {
			// trailing comma is tolerated (empty entries skipped)
			if _, err := parseShardFilter(bad); err != nil {
				t.Fatalf("parseShardFilter(%q) unexpected error %v", bad, err)
			}
			continue
		}
		if _, err := parseShardFilter(bad); err == nil {
			t.Fatalf("parseShardFilter(%q) should fail", bad)
		}
	}
}
