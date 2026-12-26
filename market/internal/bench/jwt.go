package bench

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"time"
)

// signSessionToken mints a qs_session HS256 JWT with the same claim shape the
// market API verifies (sub / ver / iat / exp / rem).
func signSessionToken(secret []byte, userID int64, version int, now time.Time, ttl time.Duration) (string, error) {
	if len(secret) == 0 {
		return "", fmt.Errorf("empty jwt secret")
	}
	if ttl <= 0 {
		ttl = 24 * time.Hour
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
	enc := base64.RawURLEncoding
	signingInput := enc.EncodeToString(header) + "." + enc.EncodeToString(payload)
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte(signingInput))
	return signingInput + "." + enc.EncodeToString(mac.Sum(nil)), nil
}
