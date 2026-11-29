// Package accesstoken verifies user access tokens with Auth's public key.
package accesstoken

import (
	"crypto/ed25519"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"os"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/oklog/ulid/v2"

	"github.com/MoloTeam/MoloTalk/backend/internal/platform/clock"
)

type Claims struct {
	UserID    string
	SessionID string
	ExpiresAt time.Time
}

type Verifier func(string) (Claims, error)

func Load(path string, source clock.Clock) (Verifier, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("cannot read access-token verification key")
	}
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "PUBLIC KEY" {
		return nil, errors.New("access-token verification key must be an Ed25519 public key")
	}
	value, err := x509.ParsePKIXPublicKey(block.Bytes)
	key, ok := value.(ed25519.PublicKey)
	if err != nil || !ok {
		return nil, errors.New("access-token verification key must be an Ed25519 public key")
	}
	parser := jwt.NewParser(jwt.WithValidMethods([]string{jwt.SigningMethodEdDSA.Alg()}),
		jwt.WithExpirationRequired(), jwt.WithTimeFunc(source.Now))
	return func(raw string) (Claims, error) {
		claims := &struct {
			SessionID string `json:"sid"`
			jwt.RegisteredClaims
		}{}
		if _, err := parser.ParseWithClaims(raw, claims, func(*jwt.Token) (any, error) { return key, nil }); err != nil {
			return Claims{}, errors.New("invalid access token")
		}
		userID, userErr := ulid.ParseStrict(claims.Subject)
		sessionID, sessionErr := ulid.ParseStrict(claims.SessionID)
		if userErr != nil || sessionErr != nil {
			return Claims{}, errors.New("invalid access token claims")
		}
		return Claims{UserID: userID.String(), SessionID: sessionID.String(), ExpiresAt: claims.ExpiresAt.Time}, nil
	}, nil
}
