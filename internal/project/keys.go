package project

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// NewJWTSecret returns a random 64 char HS256 secret.
func NewJWTSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// SignKey signs a long-lived API key (role anon or service_role) the way
// Supabase does: HS256, 10 years.
func SignKey(secret, ref, role string) (string, error) {
	now := time.Now()
	claims := jwt.MapClaims{
		"iss":  "supabase",
		"ref":  ref,
		"role": role,
		"iat":  now.Unix(),
		"exp":  now.AddDate(10, 0, 0).Unix(),
	}
	s, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(secret))
	if err != nil {
		return "", fmt.Errorf("sign %s key: %w", role, err)
	}
	return s, nil
}

// VerifyKey checks the signature and returns the role claim. It accepts keys
// signed with the project secret even when they were not issued by kilerstack
// (keys migrated from Supabase cloud). Expiry is enforced.
func VerifyKey(secret, key string) (role string, err error) {
	tok, err := jwt.Parse(key, func(t *jwt.Token) (any, error) { return []byte(secret), nil },
		jwt.WithValidMethods([]string{"HS256"}))
	if err != nil {
		return "", err
	}
	claims, ok := tok.Claims.(jwt.MapClaims)
	if !ok {
		return "", fmt.Errorf("bad claims")
	}
	role, _ = claims["role"].(string)
	if role == "" {
		return "", fmt.Errorf("no role claim")
	}
	return role, nil
}
