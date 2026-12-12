package domain

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strings"
)

func CPAMPKeyHash(rawKey string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(rawKey)))
	return hex.EncodeToString(sum[:])
}

func LoginFingerprint(rawKey, pepper string) string {
	mac := hmac.New(sha256.New, []byte(pepper))
	mac.Write([]byte(strings.TrimSpace(rawKey)))
	return hex.EncodeToString(mac.Sum(nil))
}

func HashToken(token, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(token))
	return hex.EncodeToString(mac.Sum(nil))
}

func SecureToken(byteCount int) (string, error) {
	if byteCount <= 0 {
		byteCount = 32
	}
	buf := make([]byte, byteCount)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func GenerateAPIKey(prefix string) (string, error) {
	tok, err := SecureToken(32)
	if err != nil {
		return "", err
	}
	return prefix + "-" + tok, nil
}

func MaskAPIKey(rawKey string) string {
	v := strings.TrimSpace(rawKey)
	if len(v) <= 12 {
		return "****"
	}
	return v[:8] + "..." + v[len(v)-4:]
}

func MaskHash(value string) string {
	if len(value) >= 12 {
		return "key:" + value[:8] + "..." + value[len(value)-4:]
	}
	return "key:****"
}

func ConstantEqual(left, right string) bool {
	return hmac.Equal([]byte(left), []byte(right))
}
