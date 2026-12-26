package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"quantsage/market/internal/marketpg"
)

type createMarketSymbolBody struct {
	Symbol       string `json:"symbol"`
	DisplayName  string `json:"display_name"`
	ShardID      int    `json:"shard_id"`
	IsST         bool   `json:"is_st"`
	PrevClose    int64  `json:"prev_close"`
	IssuedShares int64  `json:"issued_shares"`
	FloatShares  int64  `json:"float_shares"`
}

type createMarketBody struct {
	Name                string                   `json:"name"`
	SeasonNo            int                      `json:"season_no"`
	SeasonLabel         string                   `json:"season_label"`
	StartDate           string                   `json:"start_date"`
	EndDate             string                   `json:"end_date"`
	TradingDays         []string                 `json:"trading_days"`
	InitialCapitalCents int64                    `json:"initial_capital_cents"`
	Rules               map[string]any           `json:"rules"`
	Symbols             []createMarketSymbolBody `json:"symbols"`
}

func (s *Server) handleCreateMarket(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var body createMarketBody
	if !decodeJSON(w, r, &body) {
		return
	}
	req := marketpg.CreateSeasonRequest{
		Name: body.Name, SeasonNo: body.SeasonNo, SeasonLabel: body.SeasonLabel,
		StartDate: body.StartDate, EndDate: body.EndDate, TradingDays: body.TradingDays,
		InitialCapitalCents: body.InitialCapitalCents, Rules: body.Rules,
		ActorUserID: u.ID, RequestID: requestIDFromContext(r.Context()),
	}
	for _, sym := range body.Symbols {
		req.Symbols = append(req.Symbols, marketpg.SeasonSymbolRequest{
			Symbol: sym.Symbol, DisplayName: sym.DisplayName, ShardID: sym.ShardID, IsST: sym.IsST,
			PrevCloseCents: sym.PrevClose, IssuedShares: sym.IssuedShares, FloatShares: sym.FloatShares,
		})
	}
	summary, err := s.svc.CreateSeason(r.Context(), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, 201, summary)
}

type phaseBody struct {
	Phase string `json:"phase"`
}

func (s *Server) handleOpenMarket(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var body phaseBody
	if !decodeOptionalJSON(w, r, &body) {
		return
	}
	view, err := s.svc.OpenMarket(r.Context(), r.PathValue("id"), body.Phase, u.ID, requestIDFromContext(r.Context()))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, view)
}

func (s *Server) handleSetPhase(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var body phaseBody
	if !decodeJSON(w, r, &body) {
		return
	}
	if strings.TrimSpace(body.Phase) == "" {
		writeError(w, r, &apiError{Status: 422, Code: "VALIDATION_FAILED", Message: "phase 必填"})
		return
	}
	view, err := s.svc.SetMarketPhase(r.Context(), r.PathValue("id"), body.Phase, u.ID, requestIDFromContext(r.Context()))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, view)
}

func (s *Server) handlePauseMarket(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	view, err := s.svc.PauseMarket(r.Context(), r.PathValue("id"), u.ID, requestIDFromContext(r.Context()))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, view)
}

func (s *Server) handleResumeMarket(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	view, err := s.svc.ResumeMarket(r.Context(), r.PathValue("id"), u.ID, requestIDFromContext(r.Context()))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, view)
}

func (s *Server) handleCloseMarket(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	id := r.PathValue("id")
	reqID := requestIDFromContext(r.Context())
	if s.cfg.Drain != nil {
		result, err := s.svc.CloseMarketDay(r.Context(), id, u.ID, reqID, s.cfg.Drain)
		if err != nil {
			writeError(w, r, err)
			return
		}
		writeJSON(w, 200, result)
		return
	}
	// Multi-process mode: enqueue the close request and wait for the controller
	// process to finalize after engine / settler drain the queues.
	res, err := s.svc.RequestCloseDay(r.Context(), id, u.ID, reqID)
	if err != nil {
		writeError(w, r, err)
		return
	}
	wait := s.cfg.CloseWait
	if wait <= 0 {
		wait = 10 * time.Second
	}
	if res.Replayed {
		if res.Reconciliation != nil {
			writeJSON(w, 200, res)
			return
		}
		final, err := s.svc.WaitForDayClose(r.Context(), id, res.TradeDate, wait)
		if err != nil {
			writeError(w, r, err)
			return
		}
		final.Replayed = true
		writeJSON(w, 200, final)
		return
	}
	final, err := s.svc.WaitForDayClose(r.Context(), id, res.TradeDate, wait)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, final)
}

func (s *Server) handleNextTradingDay(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	res, err := s.svc.AdvanceTradingDay(r.Context(), r.PathValue("id"), u.ID, requestIDFromContext(r.Context()))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) handleSettleSeason(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	res, err := s.svc.SettleSeason(r.Context(), r.PathValue("id"), u.ID, requestIDFromContext(r.Context()))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) handleArchiveSeason(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	res, err := s.svc.ArchiveSeason(r.Context(), r.PathValue("id"), u.ID, requestIDFromContext(r.Context()))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) handleGetAIPopulation(w http.ResponseWriter, r *http.Request) {
	state, err := s.svc.GetAIPopulation(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, state)
}

type aiPopulationBody struct {
	Version int                           `json:"version"`
	Targets []marketpg.AIPopulationTarget `json:"targets"`
	Note    string                        `json:"note"`
}

func (s *Server) handlePutAIPopulation(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var body aiPopulationBody
	if !decodeJSON(w, r, &body) {
		return
	}
	state, err := s.svc.PutAIPopulation(r.Context(), r.PathValue("id"), body.Version, body.Targets,
		body.Note, u.ID, requestIDFromContext(r.Context()))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, state)
}

func (s *Server) handleListAIParticipants(w http.ResponseWriter, r *http.Request) {
	items, err := s.svc.ListAIParticipants(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"market_id": r.PathValue("id"), "items": items})
}

type haltBody struct {
	Reason string `json:"reason"`
}

func (s *Server) handleHaltSymbol(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var body haltBody
	if !decodeOptionalJSON(w, r, &body) {
		return
	}
	if err := s.svc.HaltSymbolAudited(r.Context(), r.PathValue("id"), r.PathValue("symbol"), body.Reason,
		u.ID, requestIDFromContext(r.Context())); err != nil {
		if errors.Is(err, marketpg.ErrNotFound) {
			writeError(w, r, &apiError{Status: 404, Code: "NOT_FOUND", Message: "标的不存在"})
			return
		}
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"market_id": r.PathValue("id"), "symbol": r.PathValue("symbol"), "status": "halted"})
}

func (s *Server) handleResumeSymbol(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	if err := s.svc.ResumeSymbolAudited(r.Context(), r.PathValue("id"), r.PathValue("symbol"),
		u.ID, requestIDFromContext(r.Context())); err != nil {
		if errors.Is(err, marketpg.ErrNotFound) {
			writeError(w, r, &apiError{Status: 404, Code: "NOT_FOUND", Message: "标的不存在"})
			return
		}
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"market_id": r.PathValue("id"), "symbol": r.PathValue("symbol"), "status": "active"})
}

type reconcileBody struct {
	Scope string `json:"scope"`
}

func (s *Server) handleReconcile(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var body reconcileBody
	if !decodeOptionalJSON(w, r, &body) {
		return
	}
	if body.Scope != "" && body.Scope != "on_demand" {
		writeError(w, r, &apiError{Status: 422, Code: "VALIDATION_FAILED", Message: "手动对账 scope 仅支持 on_demand"})
		return
	}
	res, err := marketpg.NewReconciler(s.cfg.Pool).Run(r.Context(), r.PathValue("id"), "", "on_demand", fmt.Sprintf("admin:%d", u.ID))
	if err != nil {
		if errors.Is(err, marketpg.ErrNotFound) {
			writeError(w, r, &apiError{Status: 404, Code: "MARKET_NOT_FOUND", Message: "市场不存在"})
			return
		}
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) handleGetReconciliation(w http.ResponseWriter, r *http.Request) {
	run, err := s.svc.GetReconciliationRun(r.Context(), r.PathValue("run_id"))
	if err != nil {
		if errors.Is(err, marketpg.ErrNotFound) {
			writeError(w, r, &apiError{Status: 404, Code: "NOT_FOUND", Message: "对账记录不存在"})
			return
		}
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, run)
}

type adjustmentBody struct {
	TargetAccountID string `json:"target_account_id"`
	AssetType       string `json:"asset_type"`
	Symbol          string `json:"symbol"`
	DeltaCents      int64  `json:"delta_cents"`
	Reason          string `json:"reason"`
	RelatedRefType  string `json:"related_ref_type"`
	RelatedRefID    string `json:"related_ref_id"`
	AdjustmentType  string `json:"adjustment_type"`
}

func (s *Server) handleCreateAdjustment(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	key, ok := requireIdempotencyKey(w, r)
	if !ok {
		return
	}
	var body adjustmentBody
	if !decodeJSON(w, r, &body) {
		return
	}
	if strings.TrimSpace(body.TargetAccountID) == "" || strings.TrimSpace(body.Reason) == "" || body.DeltaCents == 0 {
		writeError(w, r, &apiError{Status: 422, Code: "VALIDATION_FAILED", Message: "target_account_id、reason、非零 delta_cents 必填"})
		return
	}
	out, err := s.svc.ApplyAdjustment(r.Context(), marketpg.AdjustmentRequest{
		MarketID: r.PathValue("id"), TargetAccountID: body.TargetAccountID, AssetType: body.AssetType,
		Symbol: body.Symbol, DeltaCents: body.DeltaCents, Reason: body.Reason,
		RelatedRefType: body.RelatedRefType, RelatedRefID: body.RelatedRefID, AdjustmentType: body.AdjustmentType,
		ActorUserID: u.ID, IdempotencyKey: key,
	})
	if err != nil {
		s.logger.Error("adjustment failed", "request_id", requestIDFromContext(r.Context()), "error", err.Error())
		writeError(w, r, err)
		return
	}
	status := http.StatusCreated
	if out.Replayed {
		status = http.StatusOK
	}
	writeJSON(w, status, map[string]any{
		"request_id": out.RequestID, "status": out.Status, "replayed": out.Replayed,
		"target_before": out.TargetBefore, "target_after": out.TargetAfter,
		"contra_before": out.ContraBefore, "contra_after": out.ContraAfter,
		"executed_tx_id": out.ExecutedTxID,
	})
}

func (s *Server) handleListAdjustments(w http.ResponseWriter, r *http.Request) {
	limit, ok := parseIntQuery(r, "limit", 50, 1, 200)
	if !ok {
		writeError(w, r, &apiError{Status: 422, Code: "VALIDATION_FAILED", Message: "limit 必须是 1..200 的整数"})
		return
	}
	q := r.URL.Query()
	items, next, err := s.svc.ListAdjustmentRequests(r.Context(), r.PathValue("id"), q.Get("account_id"), q.Get("cursor"), limit)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": items, "next_cursor": next})
}

type rebuildBody struct {
	Reason string `json:"reason"`
}

func (s *Server) handleRebuildProjections(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var body rebuildBody
	if !decodeJSON(w, r, &body) {
		return
	}
	if strings.TrimSpace(body.Reason) == "" {
		writeError(w, r, &apiError{Status: 422, Code: "VALIDATION_FAILED", Message: "reason 必填"})
		return
	}
	res, err := s.svc.RebuildProjections(r.Context(), r.PathValue("id"), &u.ID, body.Reason)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) handleSurveillance(w http.ResponseWriter, r *http.Request) {
	limit, ok := parseIntQuery(r, "limit", 100, 1, 200)
	if !ok {
		writeError(w, r, &apiError{Status: 422, Code: "VALIDATION_FAILED", Message: "limit 必须是 1..200 的整数"})
		return
	}
	q := r.URL.Query()
	view, err := s.svc.QuerySurveillance(r.Context(), r.PathValue("id"), q.Get("trade_date"), q.Get("account_id"), q.Get("cursor"), limit)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, view)
}

type pauseAccountBody struct {
	Reason string `json:"reason"`
}

func (s *Server) handlePauseAccount(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var body pauseAccountBody
	if !decodeOptionalJSON(w, r, &body) {
		return
	}
	res, err := s.svc.PauseAccount(r.Context(), r.PathValue("id"), r.PathValue("account_id"),
		u.ID, requestIDFromContext(r.Context()), body.Reason)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) handleResumeAccount(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	res, err := s.svc.ResumeAccount(r.Context(), r.PathValue("id"), r.PathValue("account_id"),
		u.ID, requestIDFromContext(r.Context()))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) handleRoleLeases(w http.ResponseWriter, r *http.Request) {
	leases, err := marketpg.ListRoleLeases(r.Context(), s.cfg.Pool)
	if err != nil {
		writeError(w, r, err)
		return
	}
	if leases == nil {
		leases = []marketpg.RoleLeaseView{}
	}
	writeJSON(w, 200, map[string]any{"items": leases})
}

func (s *Server) handleEngineStatus(w http.ResponseWriter, r *http.Request) {
	view, err := s.svc.EngineStatus(r.Context(), r.PathValue("id"))
	if err != nil {
		if errors.Is(err, marketpg.ErrNotFound) {
			writeError(w, r, &apiError{Status: 404, Code: "MARKET_NOT_FOUND", Message: "市场不存在"})
			return
		}
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, view)
}
