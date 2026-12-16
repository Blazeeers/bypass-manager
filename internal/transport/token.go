package transport

import (
	"crypto/rand"
	"encoding/base64"
)

// randomToken создаёт токен сеанса с 24 байтами энтропии.
func randomToken() (string, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.URLEncoding.EncodeToString(buf)[:32], nil
}
