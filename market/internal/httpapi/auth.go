package httpapi

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const sessionCookieName = "qs_session"

type authUser struct {
	ID      int64
	Email   string
	Role    string
	Version int
}

type sessionClaims struct {
	UserID    int64
	Version   int
	IssuedAt  time.Time
	ExpiresAt time.Time
	Remember  bool
}

func b64url(data []byte) string {
	return base64.RawURLEncoding.EncodeToString(data)
}

func signSessionToken(secret []byte, userID int64, version int, now time.Time, ttl time.Duration) (string, error) {
	if len(secret) == 0 {
		return "", errors.New("empty secret")
	}
	if ttl <= 0 {
		ttl = 7 * 24 * time.Hour
	}
	header := []byte(`{"alg":"HS256","typ":"JWT"}`)
	payload, err := json.Marshal(map[string]any{
		"sub": strconv.FormatInt(userID, 10),
		"ver": version,
		"iat": now.Unix(),
		"exp": now.Add(ttl).Unix(),
		"rem": true,
	})
	if err != nil {
		return "", err
	}
	signingInput := b64url(header) + "." + b64url(payload)
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte(signingInput))
	return signingInput + "." + b64url(mac.Sum(nil)), nil
}

func verifySessionToken(token string, secret []byte, now time.Time) (sessionClaims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return sessionClaims{}, errors.New("malformed token")
	}
	headerRaw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return sessionClaims{}, errors.New("malformed header")
	}
	var header struct {
		Alg string `json:"alg"`
	}
	if err := json.Unmarshal(headerRaw, &header); err != nil || header.Alg != "HS256" {
		return sessionClaims{}, errors.New("unsupported algorithm")
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return sessionClaims{}, errors.New("malformed signature")
	}
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte(parts[0] + "." + parts[1]))
	expected := mac.Sum(nil)
	if subtle.ConstantTimeCompare(sig, expected) != 1 {
		return sessionClaims{}, errors.New("bad signature")
	}
	payloadRaw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return sessionClaims{}, errors.New("malformed payload")
	}
	var payload struct {
		Sub string   `json:"sub"`
		Ver *int     `json:"ver"`
		Iat *float64 `json:"iat"`
		Exp *float64 `json:"exp"`
		Rem *bool    `json:"rem"`
	}
	if err := json.Unmarshal(payloadRaw, &payload); err != nil {
		return sessionClaims{}, errors.New("malformed claims")
	}
	if payload.Exp == nil {
		return sessionClaims{}, errors.New("missing exp")
	}
	exp := int64(*payload.Exp)
	if now.Unix() >= exp {
		return sessionClaims{}, errors.New("token expired")
	}
	if payload.Iat != nil && int64(*payload.Iat) > now.Unix()+120 {
		return sessionClaims{}, errors.New("token issued in the future")
	}
	uid, err := strconv.ParseInt(payload.Sub, 10, 64)
	if err != nil || uid <= 0 {
		return sessionClaims{}, errors.New("invalid subject")
	}
	ver := 0
	if payload.Ver != nil {
		if *payload.Ver < 0 {
			return sessionClaims{}, errors.New("invalid version")
		}
		ver = *payload.Ver
	}
	claims := sessionClaims{
		UserID: uid, Version: ver,
		ExpiresAt: time.Unix(exp, 0).UTC(),
		Remember:  true,
	}
	if payload.Iat != nil {
		claims.IssuedAt = time.Unix(int64(*payload.Iat), 0).UTC()
	}
	if payload.Rem != nil {
		claims.Remember = *payload.Rem
	}
	return claims, nil
}

func extractToken(r *http.Request) string {
	if h := strings.TrimSpace(r.Header.Get("Authorization")); h != "" {
		if len(h) > 7 && strings.EqualFold(h[:7], "Bearer ") {
			return strings.TrimSpace(h[7:])
		}
		return ""
	}
	if c, err := r.Cookie(sessionCookieName); err == nil {
		return strings.TrimSpace(c.Value)
	}
	return ""
}

func currentUser(r *http.Request) *authUser {
	u, _ := r.Context().Value(ctxUser).(*authUser)
	return u
}

func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if len(s.cfg.JWTSecret) == 0 {
			writeError(w, r, &apiError{Status: 503, Code: "AUTH_NOT_CONFIGURED", Message: "鉴权未配置（JWT_SECRET 缺失）"})
			return
		}
		token := extractToken(r)
		if token == "" {
			writeError(w, r, &apiError{Status: 401, Code: "UNAUTHENTICATED", Message: "未登录"})
			return
		}
		claims, err := verifySessionToken(token, s.cfg.JWTSecret, s.now())
		if err != nil {
			writeError(w, r, &apiError{Status: 401, Code: "SESSION_INVALID", Message: "登录已过期，请重新登录"})
			return
		}
		var u authUser
		err = s.cfg.Pool.QueryRow(r.Context(), `
			SELECT id, COALESCE(email, ''), COALESCE(role, 'user'), COALESCE(token_version, 0)
			FROM public.users WHERE id=$1`, claims.UserID).Scan(&u.ID, &u.Email, &u.Role, &u.Version)
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, r, &apiError{Status: 401, Code: "SESSION_INVALID", Message: "登录已失效，请重新登录"})
			return
		}
		if err != nil {
			writeError(w, r, &apiError{Status: 500, Code: "INTERNAL_ERROR", Message: "服务器内部错误"})
			return
		}
		if u.Version != claims.Version {
			writeError(w, r, &apiError{Status: 401, Code: "SESSION_INVALID", Message: "登录已失效，请重新登录"})
			return
		}
		ctx := context.WithValue(r.Context(), ctxUser, &u)
		next(w, r.WithContext(ctx))
	}
}

func (s *Server) requireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u := currentUser(r)
		if u == nil || u.Role != "admin" {
			writeError(w, r, &apiError{Status: 403, Code: "ADMIN_REQUIRED", Message: "需要管理员权限"})
			return
		}
		next(w, r)
	}
}
