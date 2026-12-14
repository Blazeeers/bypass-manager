package transport

import (
	"crypto/rand"
	"encoding/base64"
)

// randomToken — токен локального сеанса (urlsafe, 24 байта энтропии,
// зеркало secrets.token_urlsafe(24) Python-эталона).
func randomToken() (string, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.URLEncoding.EncodeToString(buf)[:32], nil
}
