package marketpg

import (
	"crypto/rand"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
)

// newRandomUUID is the random source behind NewUUID. Tests (notably the S2e
// calibration matrix) may swap it for a deterministic sequence to make a
// simulation reproducible; production always uses crypto/rand.
var newRandomUUID = randomUUID

// NewUUID returns a random RFC 4122 version-4 UUID string.
func NewUUID() string { return newRandomUUID() }

func randomUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("crypto/rand failed: " + err.Error())
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return formatUUID(b)
}

// DeterministicUUID derives a stable RFC 4122 version-5-shaped UUID from a
// namespace and name. It is used for ledger account IDs, trade/fill/task IDs
// and event IDs so retries and engine recovery map to the same DB keys.
func DeterministicUUID(namespace, name string) string {
	h := sha1.New()
	_, _ = h.Write([]byte(namespace))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(name))
	sum := h.Sum(nil)
	var b [16]byte
	copy(b[:], sum[:16])
	b[6] = (b[6] & 0x0f) | 0x50
	b[8] = (b[8] & 0x3f) | 0x80
	return formatUUID(b)
}

func formatUUID(b [16]byte) string {
	var out [36]byte
	hex.Encode(out[0:8], b[0:4])
	out[8] = '-'
	hex.Encode(out[9:13], b[4:6])
	out[13] = '-'
	hex.Encode(out[14:18], b[6:8])
	out[18] = '-'
	hex.Encode(out[19:23], b[8:10])
	out[23] = '-'
	hex.Encode(out[24:36], b[10:16])
	return string(out[:])
}

// UUIDString validates and normalizes a UUID string passed by callers.
func UUIDString(s string) (string, error) {
	if len(s) != 36 || s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
		return "", fmt.Errorf("invalid uuid %q", s)
	}
	if _, err := hex.DecodeString(s[0:8] + s[9:13] + s[14:18] + s[19:23] + s[24:36]); err != nil {
		return "", fmt.Errorf("invalid uuid %q: %w", s, err)
	}
	return s, nil
}
