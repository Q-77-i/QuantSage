package httpapi

import (
	"net/http"
	"strings"
)

func splitPath(p string) []string {
	p = strings.Trim(p, "/")
	if p == "" {
		return nil
	}
	return strings.Split(p, "/")
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request, admin bool, pattern string, h http.HandlerFunc) {
	setPattern(r, pattern)
	if admin {
		s.requireAuth(s.requireAdmin(h))(w, r)
	} else {
		s.requireAuth(h)(w, r)
	}
}

func withParams(r *http.Request, kv ...string) *http.Request {
	r2 := r.Clone(r.Context())
	for i := 0; i+1 < len(kv); i += 2 {
		r2.SetPathValue(kv[i], kv[i+1])
	}
	return r2
}

func methodNotAllowed(w http.ResponseWriter, r *http.Request) {
	writeError(w, r, &apiError{Status: 405, Code: "METHOD_NOT_ALLOWED", Message: "不支持的请求方法"})
}

func notFound(w http.ResponseWriter, r *http.Request) {
	writeError(w, r, &apiError{Status: 404, Code: "NOT_FOUND", Message: "接口不存在"})
}

func (s *Server) dispatch(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/healthz":
		setPattern(r, "GET /healthz")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			methodNotAllowed(w, r)
			return
		}
		s.handleHealthz(w, r)
		return
	case "/readyz":
		setPattern(r, "GET /readyz")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			methodNotAllowed(w, r)
			return
		}
		s.handleReadyz(w, r)
		return
	case "/metrics":
		setPattern(r, "GET /metrics")
		if r.Method != http.MethodGet {
			methodNotAllowed(w, r)
			return
		}
		s.handleMetrics(w, r)
		return
	}
	seg := splitPath(r.URL.Path)
	if len(seg) < 3 || seg[0] != "api" || seg[1] != "v1" {
		setPattern(r, "unmatched")
		notFound(w, r)
		return
	}
	if seg[2] == "market" {
		s.dispatchMarket(w, r, seg[3:])
		return
	}
	if seg[2] == "admin" && len(seg) >= 4 && seg[3] == "market" {
		s.dispatchAdmin(w, r, seg[4:])
		return
	}
	setPattern(r, "unmatched")
	notFound(w, r)
}

func (s *Server) dispatchMarket(w http.ResponseWriter, r *http.Request, rest []string) {
	get := r.Method == http.MethodGet
	post := r.Method == http.MethodPost
	del := r.Method == http.MethodDelete
	if len(rest) == 1 && rest[0] == "markets" {
		if !get {
			methodNotAllowed(w, r)
			return
		}
		s.serve(w, r, false, "GET /api/v1/market/markets", s.handleListMarkets)
		return
	}
	if len(rest) == 2 && rest[0] == "markets" {
		if !get {
			methodNotAllowed(w, r)
			return
		}
		s.serve(w, withParams(r, "id", rest[1]), false, "GET /api/v1/market/markets/{id}", s.handleGetMarket)
		return
	}
	if len(rest) == 2 && rest[0] == "me" && rest[1] == "seasons" {
		if !get {
			methodNotAllowed(w, r)
			return
		}
		s.serve(w, r, false, "GET /api/v1/market/me/seasons", s.handleMySeasons)
		return
	}
	if len(rest) == 1 && rest[0] == "ws" {
		if !get {
			methodNotAllowed(w, r)
			return
		}
		s.serve(w, r, false, "GET /api/v1/market/ws", s.handleWS)
		return
	}
	if len(rest) >= 2 && rest[0] == "orders" {
		orderID := rest[1]
		switch {
		case len(rest) == 2 && get:
			s.serve(w, withParams(r, "order_id", orderID), false, "GET /api/v1/market/orders/{order_id}", s.handleGetOrder)
			return
		case len(rest) == 3 && rest[2] == "events" && get:
			s.serve(w, withParams(r, "order_id", orderID), false, "GET /api/v1/market/orders/{order_id}/events", s.handleOrderEvents)
			return
		case len(rest) == 3 && rest[2] == "cancel" && post:
			s.serve(w, withParams(r, "order_id", orderID), false, "POST /api/v1/market/orders/{order_id}/cancel", s.handleCancelOrder)
			return
		}
		setPattern(r, "unmatched")
		if len(rest) == 2 || (len(rest) == 3 && (rest[2] == "events" || rest[2] == "cancel")) {
			methodNotAllowed(w, r)
		} else {
			notFound(w, r)
		}
		return
	}
	if len(rest) < 2 {
		setPattern(r, "unmatched")
		notFound(w, r)
		return
	}
	id := rest[0]
	sub := rest[1:]
	if len(sub) == 1 {
		r2 := withParams(r, "id", id)
		switch sub[0] {
		case "symbols":
			if get {
				s.serve(w, r2, false, "GET /api/v1/market/{id}/symbols", s.handleSymbols)
				return
			}
		case "snapshot":
			if get {
				s.serve(w, r2, false, "GET /api/v1/market/{id}/snapshot", s.handleSnapshot)
				return
			}
		case "participants":
			if get {
				s.serve(w, r2, false, "GET /api/v1/market/{id}/participants", s.handleParticipants)
				return
			}
		case "leaderboard":
			if get {
				s.serve(w, r2, false, "GET /api/v1/market/{id}/leaderboard", s.handleLeaderboard)
				return
			}
		case "settlement-report":
			if get {
				s.serve(w, r2, false, "GET /api/v1/market/{id}/settlement-report", s.handleSettlementReport)
				return
			}
		case "accounts":
			if post {
				s.serve(w, r2, false, "POST /api/v1/market/{id}/accounts", s.handleJoinSeason)
				return
			}
		case "orders":
			if post {
				s.serve(w, r2, false, "POST /api/v1/market/{id}/orders", s.handleSubmitOrder)
				return
			}
		default:
			setPattern(r, "unmatched")
			notFound(w, r)
			return
		}
		setPattern(r, "unmatched")
		methodNotAllowed(w, r)
		return
	}
	if len(sub) == 2 && sub[0] == "me" {
		r2 := withParams(r, "id", id)
		switch sub[1] {
		case "account":
			if get {
				s.serve(w, r2, false, "GET /api/v1/market/{id}/me/account", s.handleMyAccount)
				return
			}
		case "positions":
			if get {
				s.serve(w, r2, false, "GET /api/v1/market/{id}/me/positions", s.handleMyPositions)
				return
			}
		case "orders":
			if get {
				s.serve(w, r2, false, "GET /api/v1/market/{id}/me/orders", s.handleMyOrders)
				return
			}
		case "trades":
			if get {
				s.serve(w, r2, false, "GET /api/v1/market/{id}/me/trades", s.handleMyTrades)
				return
			}
		case "ledger":
			if get {
				s.serve(w, r2, false, "GET /api/v1/market/{id}/me/ledger", s.handleMyLedger)
				return
			}
		case "equity":
			if get {
				s.serve(w, r2, false, "GET /api/v1/market/{id}/me/equity", s.handleMyEquity)
				return
			}
		case "strategy-bindings":
			if get {
				s.serve(w, r2, false, "GET /api/v1/market/{id}/me/strategy-bindings", s.handleListStrategyBindings)
				return
			}
			if post {
				s.serve(w, r2, false, "POST /api/v1/market/{id}/me/strategy-bindings", s.handleBindStrategy)
				return
			}
		default:
			setPattern(r, "unmatched")
			notFound(w, r)
			return
		}
		setPattern(r, "unmatched")
		methodNotAllowed(w, r)
		return
	}
	if len(sub) == 3 && sub[0] == "me" && sub[1] == "strategy-bindings" && del {
		s.serve(w, withParams(r, "id", id, "binding_id", sub[2]), false,
			"DELETE /api/v1/market/{id}/me/strategy-bindings/{binding_id}", s.handleRevokeStrategy)
		return
	}
	if len(sub) == 3 && sub[0] == "symbols" && get {
		r2 := withParams(r, "id", id, "symbol", sub[1])
		switch sub[2] {
		case "orderbook":
			s.serve(w, r2, false, "GET /api/v1/market/{id}/symbols/{symbol}/orderbook", s.handleOrderbook)
			return
		case "trades":
			s.serve(w, r2, false, "GET /api/v1/market/{id}/symbols/{symbol}/trades", s.handleSymbolTrades)
			return
		case "bars":
			s.serve(w, r2, false, "GET /api/v1/market/{id}/symbols/{symbol}/bars", s.handleSymbolBars)
			return
		}
	}
	setPattern(r, "unmatched")
	notFound(w, r)
}

func (s *Server) dispatchAdmin(w http.ResponseWriter, r *http.Request, rest []string) {
	get := r.Method == http.MethodGet
	post := r.Method == http.MethodPost
	put := r.Method == http.MethodPut
	if len(rest) == 1 && rest[0] == "markets" {
		if !post {
			methodNotAllowed(w, r)
			return
		}
		s.serve(w, r, true, "POST /api/v1/admin/market/markets", s.handleCreateMarket)
		return
	}
	if len(rest) == 1 && rest[0] == "role-leases" {
		if !get {
			methodNotAllowed(w, r)
			return
		}
		s.serve(w, r, true, "GET /api/v1/admin/market/role-leases", s.handleRoleLeases)
		return
	}
	if len(rest) == 2 && rest[0] == "reconciliations" {
		if !get {
			methodNotAllowed(w, r)
			return
		}
		s.serve(w, withParams(r, "run_id", rest[1]), true,
			"GET /api/v1/admin/market/reconciliations/{run_id}", s.handleGetReconciliation)
		return
	}
	if len(rest) < 3 || rest[0] != "markets" {
		setPattern(r, "unmatched")
		notFound(w, r)
		return
	}
	id := rest[1]
	sub := rest[2:]
	r2 := withParams(r, "id", id)
	if len(sub) == 1 {
		switch sub[0] {
		case "open":
			if post {
				s.serve(w, r2, true, "POST /api/v1/admin/market/markets/{id}/open", s.handleOpenMarket)
				return
			}
		case "phase":
			if post {
				s.serve(w, r2, true, "POST /api/v1/admin/market/markets/{id}/phase", s.handleSetPhase)
				return
			}
		case "pause":
			if post {
				s.serve(w, r2, true, "POST /api/v1/admin/market/markets/{id}/pause", s.handlePauseMarket)
				return
			}
		case "resume":
			if post {
				s.serve(w, r2, true, "POST /api/v1/admin/market/markets/{id}/resume", s.handleResumeMarket)
				return
			}
		case "close":
			if post {
				s.serve(w, r2, true, "POST /api/v1/admin/market/markets/{id}/close", s.handleCloseMarket)
				return
			}
		case "next-day":
			if post {
				s.serve(w, r2, true, "POST /api/v1/admin/market/markets/{id}/next-day", s.handleNextTradingDay)
				return
			}
		case "settle":
			if post {
				s.serve(w, r2, true, "POST /api/v1/admin/market/markets/{id}/settle", s.handleSettleSeason)
				return
			}
		case "archive":
			if post {
				s.serve(w, r2, true, "POST /api/v1/admin/market/markets/{id}/archive", s.handleArchiveSeason)
				return
			}
		case "reconcile":
			if post {
				s.serve(w, r2, true, "POST /api/v1/admin/market/markets/{id}/reconcile", s.handleReconcile)
				return
			}
		case "adjustment-requests":
			if post {
				s.serve(w, r2, true, "POST /api/v1/admin/market/markets/{id}/adjustment-requests", s.handleCreateAdjustment)
				return
			}
			if get {
				s.serve(w, r2, true, "GET /api/v1/admin/market/markets/{id}/adjustment-requests", s.handleListAdjustments)
				return
			}
		case "surveillance":
			if get {
				s.serve(w, r2, true, "GET /api/v1/admin/market/markets/{id}/surveillance", s.handleSurveillance)
				return
			}
		case "ai-population":
			if get {
				s.serve(w, r2, true, "GET /api/v1/admin/market/markets/{id}/ai-population", s.handleGetAIPopulation)
				return
			}
			if put {
				s.serve(w, r2, true, "PUT /api/v1/admin/market/markets/{id}/ai-population", s.handlePutAIPopulation)
				return
			}
		case "ai-participants":
			if get {
				s.serve(w, r2, true, "GET /api/v1/admin/market/markets/{id}/ai-participants", s.handleListAIParticipants)
				return
			}
		case "engine-status":
			if get {
				s.serve(w, r2, true, "GET /api/v1/admin/market/markets/{id}/engine-status", s.handleEngineStatus)
				return
			}
		case "settlement-report":
			if get {
				s.serve(w, r2, true, "GET /api/v1/admin/market/markets/{id}/settlement-report", s.handleSettlementReport)
				return
			}
		default:
			setPattern(r, "unmatched")
			notFound(w, r)
			return
		}
		setPattern(r, "unmatched")
		methodNotAllowed(w, r)
		return
	}
	if len(sub) == 2 && sub[0] == "projections" && sub[1] == "rebuild" && post {
		s.serve(w, r2, true, "POST /api/v1/admin/market/markets/{id}/projections/rebuild", s.handleRebuildProjections)
		return
	}
	if len(sub) == 3 && sub[0] == "surveillance" && post && (sub[2] == "pause" || sub[2] == "resume") {
		r3 := withParams(r, "id", id, "account_id", sub[1])
		if sub[2] == "pause" {
			s.serve(w, r3, true, "POST /api/v1/admin/market/markets/{id}/surveillance/{account_id}/pause", s.handlePauseAccount)
		} else {
			s.serve(w, r3, true, "POST /api/v1/admin/market/markets/{id}/surveillance/{account_id}/resume", s.handleResumeAccount)
		}
		return
	}
	if len(sub) == 3 && sub[0] == "symbols" && post && (sub[2] == "halt" || sub[2] == "resume") {
		r3 := withParams(r, "id", id, "symbol", sub[1])
		if sub[2] == "halt" {
			s.serve(w, r3, true, "POST /api/v1/admin/market/markets/{id}/symbols/{symbol}/halt", s.handleHaltSymbol)
		} else {
			s.serve(w, r3, true, "POST /api/v1/admin/market/markets/{id}/symbols/{symbol}/resume", s.handleResumeSymbol)
		}
		return
	}
	setPattern(r, "unmatched")
	notFound(w, r)
}
