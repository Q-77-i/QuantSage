package httpapi

import (
	"errors"
	"net/http"

	"quantsage/market/internal/marketpg"
)

func (s *Server) accountForUser(w http.ResponseWriter, r *http.Request) (string, bool) {
	u := currentUser(r)
	id, err := s.svc.AccountIDForUser(r.Context(), r.PathValue("id"), u.ID)
	if err != nil {
		if errors.Is(err, marketpg.ErrNotFound) {
			writeError(w, r, &apiError{Status: 404, Code: "ACCOUNT_NOT_FOUND", Message: "尚未加入本赛季"})
			return "", false
		}
		writeError(w, r, err)
		return "", false
	}
	return id, true
}

func (s *Server) handleJoinSeason(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	if _, ok := requireIdempotencyKey(w, r); !ok {
		return
	}
	sum, created, err := s.svc.JoinSeason(r.Context(), r.PathValue("id"), u.ID, requestIDFromContext(r.Context()))
	if err != nil {
		writeError(w, r, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, sum)
}

func (s *Server) handleMyAccount(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	sum, err := s.svc.AccountSummaryByUser(r.Context(), r.PathValue("id"), u.ID)
	if err != nil {
		if errors.Is(err, marketpg.ErrNotFound) {
			writeError(w, r, &apiError{Status: 404, Code: "ACCOUNT_NOT_FOUND", Message: "尚未加入本赛季"})
			return
		}
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, sum)
}

func (s *Server) handleMyPositions(w http.ResponseWriter, r *http.Request) {
	accountID, ok := s.accountForUser(w, r)
	if !ok {
		return
	}
	limit, ok := parseIntQuery(r, "limit", 50, 1, 200)
	if !ok {
		writeError(w, r, &apiError{Status: 422, Code: "VALIDATION_FAILED", Message: "limit 必须是 1..200 的整数"})
		return
	}
	items, next, err := s.svc.Positions(r.Context(), r.PathValue("id"), accountID, r.URL.Query().Get("cursor"), limit)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": items, "next_cursor": next})
}

func (s *Server) handleMyOrders(w http.ResponseWriter, r *http.Request) {
	accountID, ok := s.accountForUser(w, r)
	if !ok {
		return
	}
	limit, ok := parseIntQuery(r, "limit", 50, 1, 200)
	if !ok {
		writeError(w, r, &apiError{Status: 422, Code: "VALIDATION_FAILED", Message: "limit 必须是 1..200 的整数"})
		return
	}
	q := r.URL.Query()
	items, next, err := s.svc.AccountOrders(r.Context(), r.PathValue("id"), accountID,
		q.Get("status"), q.Get("symbol"), q.Get("from"), q.Get("to"), q.Get("cursor"), limit)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": items, "next_cursor": next})
}

func (s *Server) handleMyTrades(w http.ResponseWriter, r *http.Request) {
	accountID, ok := s.accountForUser(w, r)
	if !ok {
		return
	}
	limit, ok := parseIntQuery(r, "limit", 50, 1, 200)
	if !ok {
		writeError(w, r, &apiError{Status: 422, Code: "VALIDATION_FAILED", Message: "limit 必须是 1..200 的整数"})
		return
	}
	items, next, err := s.svc.AccountFills(r.Context(), r.PathValue("id"), accountID,
		r.URL.Query().Get("symbol"), r.URL.Query().Get("cursor"), limit)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": items, "next_cursor": next})
}

func (s *Server) handleMyLedger(w http.ResponseWriter, r *http.Request) {
	accountID, ok := s.accountForUser(w, r)
	if !ok {
		return
	}
	limit, ok := parseIntQuery(r, "limit", 50, 1, 200)
	if !ok {
		writeError(w, r, &apiError{Status: 422, Code: "VALIDATION_FAILED", Message: "limit 必须是 1..200 的整数"})
		return
	}
	items, next, err := s.svc.AccountLedger(r.Context(), r.PathValue("id"), accountID,
		r.URL.Query().Get("type"), r.URL.Query().Get("cursor"), limit)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": items, "next_cursor": next})
}

func (s *Server) handleMyEquity(w http.ResponseWriter, r *http.Request) {
	accountID, ok := s.accountForUser(w, r)
	if !ok {
		return
	}
	limit, ok := parseIntQuery(r, "limit", 200, 1, 500)
	if !ok {
		writeError(w, r, &apiError{Status: 422, Code: "VALIDATION_FAILED", Message: "limit 必须是 1..500 的整数"})
		return
	}
	q := r.URL.Query()
	items, err := s.svc.AccountEquity(r.Context(), r.PathValue("id"), accountID, q.Get("from"), q.Get("to"), limit)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": items})
}

func (s *Server) handleMySeasons(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	items, err := s.svc.UserSeasons(r.Context(), u.ID)
	if err != nil {
		s.logger.Error("user seasons failed", "request_id", requestIDFromContext(r.Context()), "error", err.Error())
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": items})
}

type bindStrategyBody struct {
	StrategyID      string         `json:"strategy_id"`
	StrategyVersion int            `json:"strategy_version"`
	BacktestRunID   string         `json:"backtest_run_id"`
	DecisionTime    string         `json:"decision_time"`
	Params          map[string]any `json:"params"`
}

func (s *Server) handleListStrategyBindings(w http.ResponseWriter, r *http.Request) {
	accountID, ok := s.accountForUser(w, r)
	if !ok {
		return
	}
	items, err := s.svc.ListStrategyBindings(r.Context(), r.PathValue("id"), accountID)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": items})
}

func (s *Server) handleBindStrategy(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	if _, ok := requireIdempotencyKey(w, r); !ok {
		return
	}
	var body bindStrategyBody
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.DecisionTime == "" {
		body.DecisionTime = "pre_open"
	}
	view, err := s.svc.BindStrategy(r.Context(), marketpg.BindStrategyRequest{
		MarketID: r.PathValue("id"), StrategyID: body.StrategyID, StrategyVersion: body.StrategyVersion,
		BacktestRunID: body.BacktestRunID, DecisionTime: body.DecisionTime, Params: body.Params,
		ActorUserID: u.ID, RequestID: requestIDFromContext(r.Context()),
	})
	if err != nil {
		writeError(w, r, err)
		return
	}
	status := http.StatusCreated
	if view.Replayed {
		status = http.StatusOK
	}
	writeJSON(w, status, view)
}

func (s *Server) handleRevokeStrategy(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	view, err := s.svc.RevokeStrategyBinding(r.Context(), r.PathValue("id"), u.ID, r.PathValue("binding_id"),
		requestIDFromContext(r.Context()))
	if err != nil {
		if errors.Is(err, marketpg.ErrNotFound) {
			writeError(w, r, &apiError{Status: 404, Code: "NOT_FOUND", Message: "策略绑定不存在"})
			return
		}
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, view)
}
