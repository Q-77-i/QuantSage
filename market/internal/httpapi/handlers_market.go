package httpapi

import (
	"errors"
	"net/http"
	"strings"

	"quantsage/market/internal/marketpg"
)

func (s *Server) handleListMarkets(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	items, err := s.svc.ListMarkets(r.Context(), u.ID)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": items})
}

func (s *Server) handleGetMarket(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	id := r.PathValue("id")
	detail, err := s.svc.GetMarket(r.Context(), id)
	if err != nil {
		writeError(w, r, err)
		return
	}
	if acct, err := s.svc.AccountIDForUser(r.Context(), id, u.ID); err == nil {
		detail.MyAccountID = &acct
	} else if !errors.Is(err, marketpg.ErrNotFound) {
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, detail)
}

func (s *Server) handleSymbols(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	items, err := s.svc.ListSymbols(r.Context(), id)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"market_id": id, "items": items})
}

func (s *Server) handleOrderbook(w http.ResponseWriter, r *http.Request) {
	depth, ok := parseIntQuery(r, "depth", 10, 1, 100)
	if !ok {
		writeError(w, r, &apiError{Status: 422, Code: "VALIDATION_FAILED", Message: "depth 必须是 1..100 的整数"})
		return
	}
	view, err := s.svc.Orderbook(r.Context(), r.PathValue("id"), r.PathValue("symbol"), depth)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, view)
}

func (s *Server) handleSymbolTrades(w http.ResponseWriter, r *http.Request) {
	limit, ok := parseIntQuery(r, "limit", 100, 1, 200)
	if !ok {
		writeError(w, r, &apiError{Status: 422, Code: "VALIDATION_FAILED", Message: "limit 必须是 1..200 的整数"})
		return
	}
	items, next, err := s.svc.SymbolTrades(r.Context(), r.PathValue("id"), r.PathValue("symbol"), r.URL.Query().Get("cursor"), limit)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": items, "next_cursor": next})
}

func (s *Server) handleSymbolBars(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	interval := q.Get("interval")
	if interval == "" {
		interval = "1d"
	}
	items, err := s.svc.SymbolBars(r.Context(), r.PathValue("id"), r.PathValue("symbol"), interval, q.Get("from"), q.Get("to"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{
		"market_id": r.PathValue("id"), "symbol": r.PathValue("symbol"), "interval": interval, "items": items,
	})
}

func (s *Server) handleSnapshot(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	id := r.PathValue("id")
	market, err := s.svc.GetMarket(r.Context(), id)
	if err != nil {
		writeError(w, r, err)
		return
	}
	symbols, err := s.svc.ListSymbols(r.Context(), id)
	if err != nil {
		writeError(w, r, err)
		return
	}
	if filter := strings.TrimSpace(r.URL.Query().Get("symbols")); filter != "" {
		want := map[string]bool{}
		for _, sym := range strings.Split(filter, ",") {
			want[strings.TrimSpace(sym)] = true
		}
		filtered := make([]marketpg.SymbolView, 0, len(symbols))
		for _, sv := range symbols {
			if want[sv.Symbol] {
				filtered = append(filtered, sv)
			}
		}
		symbols = filtered
	}
	var account *marketpg.AccountSummaryView
	if sum, err := s.svc.AccountSummaryByUser(r.Context(), id, u.ID); err == nil {
		account = &sum
		market.MyAccountID = &sum.AccountID
	} else if !errors.Is(err, marketpg.ErrNotFound) {
		writeError(w, r, err)
		return
	}
	seq, err := s.svc.MarketSeq(r.Context(), id)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{
		"market":      market,
		"symbols":     symbols,
		"account":     account,
		"seq":         seq,
		"server_time": s.now().UTC().Format("2006-01-02T15:04:05.000Z"),
	})
}

func (s *Server) handleParticipants(w http.ResponseWriter, r *http.Request) {
	limit, ok := parseIntQuery(r, "limit", 50, 1, 200)
	if !ok {
		writeError(w, r, &apiError{Status: 422, Code: "VALIDATION_FAILED", Message: "limit 必须是 1..200 的整数"})
		return
	}
	items, next, err := s.svc.Participants(r.Context(), r.PathValue("id"), r.URL.Query().Get("cursor"), limit)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": items, "next_cursor": next})
}

func (s *Server) handleLeaderboard(w http.ResponseWriter, r *http.Request) {
	limit, ok := parseIntQuery(r, "limit", 50, 1, 200)
	if !ok {
		writeError(w, r, &apiError{Status: 422, Code: "VALIDATION_FAILED", Message: "limit 必须是 1..200 的整数"})
		return
	}
	offset, err := marketpg.DecodeOffsetCursor(r.URL.Query().Get("cursor"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	ownerType := r.URL.Query().Get("owner_type")
	if ownerType != "" && ownerType != "human" && ownerType != "ai" {
		writeError(w, r, &apiError{Status: 422, Code: "VALIDATION_FAILED", Message: "owner_type 只能是 human 或 ai"})
		return
	}
	view, err := s.svc.Leaderboard(r.Context(), r.PathValue("id"), r.URL.Query().Get("metric"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	if ownerType != "" {
		filtered := make([]marketpg.LeaderboardRow, 0, len(view.Items))
		for _, row := range view.Items {
			if row.OwnerType == ownerType {
				filtered = append(filtered, row)
			}
		}
		view.Items = filtered
		view.SufficientCount, view.InsufficientCount = 0, 0
		for _, row := range filtered {
			if row.SampleSufficient {
				view.SufficientCount++
			} else {
				view.InsufficientCount++
			}
		}
	}
	total := len(view.Items)
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}
	page := view
	page.Items = view.Items[offset:end]
	next := ""
	if end < total {
		next = marketpg.EncodeOffsetCursor(end)
	}
	writeJSON(w, 200, map[string]any{
		"market_id": page.MarketID, "metric": page.Metric, "generated_at": page.GeneratedAt,
		"items": page.Items, "next_cursor": next,
		"sufficient_count": page.SufficientCount, "insufficient_count": page.InsufficientCount,
	})
}

func (s *Server) handleSettlementReport(w http.ResponseWriter, r *http.Request) {
	view, err := s.svc.SettlementReport(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, view)
}
