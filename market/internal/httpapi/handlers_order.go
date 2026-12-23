package httpapi

import (
	"errors"
	"net/http"
	"strings"

	"quantsage/market/internal/domain"
	"quantsage/market/internal/marketpg"
)

type submitOrderBody struct {
	ClientOrderID string `json:"client_order_id"`
	Symbol        string `json:"symbol"`
	Side          string `json:"side"`
	OrderType     string `json:"order_type"`
	TIF           string `json:"tif"`
	Price         *int64 `json:"price"`
	Qty           int64  `json:"qty"`
}

func validateSubmitBody(b *submitOrderBody) string {
	if strings.TrimSpace(b.ClientOrderID) == "" {
		return "client_order_id 必填"
	}
	if strings.TrimSpace(b.Symbol) == "" {
		return "symbol 必填"
	}
	side := strings.ToLower(strings.TrimSpace(b.Side))
	if side != "buy" && side != "sell" {
		return "side 必须是 buy 或 sell"
	}
	orderType := strings.ToLower(strings.TrimSpace(b.OrderType))
	if orderType != "limit" && orderType != "market" {
		return "order_type 必须是 limit 或 market"
	}
	tif := strings.ToLower(strings.TrimSpace(b.TIF))
	if tif != "day" && tif != "ioc" {
		return "tif 必须是 day 或 ioc"
	}
	if b.Qty <= 0 {
		return "qty 必须为正整数"
	}
	if orderType == "limit" {
		if b.Price == nil || *b.Price <= 0 {
			return "限价单必须提供正整数 price（分）"
		}
	} else {
		if b.Price != nil && *b.Price != 0 {
			return "市价单不能提供 price"
		}
		if tif != "ioc" {
			return "市价单必须 tif=ioc"
		}
	}
	return ""
}

func (s *Server) handleSubmitOrder(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	marketID := r.PathValue("id")
	var body submitOrderBody
	if !decodeJSON(w, r, &body) {
		return
	}
	if msg := validateSubmitBody(&body); msg != "" {
		writeError(w, r, &apiError{Status: 422, Code: "VALIDATION_FAILED", Message: msg})
		return
	}
	accountID, err := s.svc.AccountIDForUser(r.Context(), marketID, u.ID)
	if err != nil {
		if errors.Is(err, marketpg.ErrNotFound) {
			writeError(w, r, &apiError{Status: 409, Code: "ACCOUNT_NOT_JOINED", Message: "尚未加入本赛季，请先开户"})
			return
		}
		writeError(w, r, err)
		return
	}
	var price int64
	if body.Price != nil {
		price = *body.Price
	}
	view, err := s.svc.SubmitOrder(r.Context(), marketpg.SubmitOrderRequest{
		MarketID: marketID, AccountID: accountID, ClientOrderID: body.ClientOrderID,
		Symbol:     strings.TrimSpace(body.Symbol),
		Side:       domain.Side(strings.ToLower(strings.TrimSpace(body.Side))),
		OrderType:  domain.OrderType(strings.ToLower(strings.TrimSpace(body.OrderType))),
		TIF:        domain.TIF(strings.ToLower(strings.TrimSpace(body.TIF))),
		PriceCents: price, Qty: body.Qty, Origin: "manual",
	})
	if err != nil {
		writeError(w, r, err)
		return
	}
	pub, err := s.svc.OrderPublicByID(r.Context(), view.ID)
	if err != nil {
		writeError(w, r, err)
		return
	}
	pub.Replayed = view.Replayed
	status := http.StatusCreated
	if view.Replayed {
		status = http.StatusOK
	}
	writeJSON(w, status, pub)
}

func (s *Server) handleCancelOrder(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	if _, ok := requireIdempotencyKey(w, r); !ok {
		return
	}
	orderID := r.PathValue("order_id")
	marketID, accountID, _, err := s.svc.OrderOwnership(r.Context(), orderID, u.ID)
	if err != nil {
		if errors.Is(err, marketpg.ErrNotFound) {
			writeError(w, r, &apiError{Status: 404, Code: "ORDER_NOT_FOUND", Message: "订单不存在"})
			return
		}
		writeError(w, r, err)
		return
	}
	view, err := s.svc.RequestCancel(r.Context(), marketID, accountID, orderID)
	if err != nil {
		writeError(w, r, err)
		return
	}
	pub, err := s.svc.OrderPublicByID(r.Context(), view.ID)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, pub)
}

func (s *Server) handleGetOrder(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	detail, err := s.svc.OrderDetailForUser(r.Context(), r.PathValue("order_id"), u.ID)
	if err != nil {
		if errors.Is(err, marketpg.ErrNotFound) {
			writeError(w, r, &apiError{Status: 404, Code: "ORDER_NOT_FOUND", Message: "订单不存在"})
			return
		}
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, detail)
}

func (s *Server) handleOrderEvents(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	events, err := s.svc.OrderEventsForUser(r.Context(), r.PathValue("order_id"), u.ID)
	if err != nil {
		if errors.Is(err, marketpg.ErrNotFound) {
			writeError(w, r, &apiError{Status: 404, Code: "ORDER_NOT_FOUND", Message: "订单不存在"})
			return
		}
		writeError(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"order_id": r.PathValue("order_id"), "items": events})
}
