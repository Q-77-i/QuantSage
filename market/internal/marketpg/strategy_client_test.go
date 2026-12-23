package marketpg

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestHTTPStrategyClientContract(t *testing.T) {
	var gotPath, gotToken string
	var gotReq StrategyDecisionRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotToken = r.Header.Get("X-Internal-Token")
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"signals":[{"side":"buy","reason":"breakout","event_id":null}],"bars":12,"last_bar_date":"2026-12-24"}`))
	}))
	defer srv.Close()
	client := NewHTTPStrategyClient(srv.URL+"/internal/market/strategy-decision", "internal-token", 2*time.Second)
	resp, err := client.Decide(context.Background(), StrategyDecisionRequest{
		StrategyID: "11111111-1111-1111-1111-111111111111", StrategyVersion: 2,
		BacktestRunID: "22222222-2222-2222-2222-222222222222", Symbol: "600519",
		DecisionDate: "2026-12-25", AnchorDate: "2026-12-24", AnchorPrevCloseCents: 100000,
		MarketBars:   []StrategyBar{{TradeDate: "2026-12-24", OpenCents: 1000, HighCents: 1000, LowCents: 1000, CloseCents: 1000, Volume: 10}},
		Account:      StrategyAccountSnapshot{CashAvailableCents: 1, EquityCents: 1},
		LookbackBars: 250,
	})
	if err != nil {
		t.Fatalf("Decide: %v", err)
	}
	if gotPath != "/internal/market/strategy-decision" || gotToken != "internal-token" {
		t.Fatalf("request path/token = %q/%q", gotPath, gotToken)
	}
	if gotReq.Symbol != "600519" || len(gotReq.MarketBars) != 1 || gotReq.AnchorPrevCloseCents != 100000 {
		t.Fatalf("decoded request = %+v", gotReq)
	}
	if !resp.OK || len(resp.Signals) != 1 || resp.Signals[0].Side != "buy" || resp.Bars != 12 || resp.LastBarDate != "2026-12-24" {
		t.Fatalf("decoded response = %+v", resp)
	}

	// Non-200 HTTP status becomes a client error.
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"detail":"boom"}`))
	}))
	defer errSrv.Close()
	badClient := NewHTTPStrategyClient(errSrv.URL, "", time.Second)
	if _, err := badClient.Decide(context.Background(), StrategyDecisionRequest{}); err == nil {
		t.Fatal("non-200 response must error")
	}

	// Strategy rejection envelope comes back as ok=false (not a transport error).
	rejSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ok":false,"error":{"code":"STRATEGY_REJECTED","message":"line 3: boom","line":3}}`))
	}))
	defer rejSrv.Close()
	rejClient := NewHTTPStrategyClient(rejSrv.URL, "", time.Second)
	resp, err = rejClient.Decide(context.Background(), StrategyDecisionRequest{})
	if err != nil {
		t.Fatalf("rejection envelope transport err: %v", err)
	}
	if resp.OK || resp.Error == nil || resp.Error.Code != "STRATEGY_REJECTED" || resp.Error.Line != 3 {
		t.Fatalf("rejection envelope = %+v", resp)
	}
}
