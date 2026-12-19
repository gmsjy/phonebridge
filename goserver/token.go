package main

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

func loadOrCreateToken(path, explicit string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	if data, err := os.ReadFile(path); err == nil {
		token := strings.TrimSpace(string(data))
		if len(token) >= 16 {
			return token, nil
		}
	}

	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return token, err
	}
	if err := os.WriteFile(path, []byte(token+"\n"), 0o600); err != nil {
		return token, err
	}
	return token, nil
}

func requestToken(r *http.Request) string {
	if token := r.Header.Get("X-Bridge-Token"); token != "" {
		return token
	}
	return r.URL.Query().Get("token")
}

func tokenMatches(r *http.Request, token string) bool {
	got := requestToken(r)
	if len(got) != len(token) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(token)) == 1
}
