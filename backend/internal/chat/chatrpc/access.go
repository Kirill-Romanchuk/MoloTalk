package chatrpc

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"os"

	"github.com/golang-jwt/jwt/v5"
	"github.com/oklog/ulid/v2"

	"github.com/MoloTeam/MoloTalk/backend/internal/platform/clock"
)

// LoadTokenVerifier loads Auth's public key, so Chat can verify tokens without signing them.
func LoadTokenVerifier(path string, source clock.Clock) (VerifyToken, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("chat: cannot read CHAT_JWT_VERIFY_KEY_FILE")
	}
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "PUBLIC KEY" {
		return nil, errors.New("chat: CHAT_JWT_VERIFY_KEY_FILE must contain an Ed25519 public key")
	}
	value, err := x509.ParsePKIXPublicKey(block.Bytes)
	key, ok := value.(ed25519.PublicKey)
	if err != nil || !ok {
		return nil, errors.New("chat: CHAT_JWT_VERIFY_KEY_FILE must contain an Ed25519 public key")
	}

	parser := jwt.NewParser(jwt.WithValidMethods([]string{jwt.SigningMethodEdDSA.Alg()}),
		jwt.WithExpirationRequired(), jwt.WithTimeFunc(source.Now))
	return func(_ context.Context, raw string) (string, error) {
		claims := &struct {
			SessionID string `json:"sid"`
			jwt.RegisteredClaims
		}{}
		if _, err := parser.ParseWithClaims(raw, claims, func(*jwt.Token) (any, error) { return key, nil }); err != nil {
			return "", errors.New("chat: invalid access token")
		}
		userID, userErr := ulid.ParseStrict(claims.Subject)
		_, sessionErr := ulid.ParseStrict(claims.SessionID)
		if userErr != nil || sessionErr != nil {
			return "", errors.New("chat: invalid access token claims")
		}
		return userID.String(), nil
	}, nil
}
