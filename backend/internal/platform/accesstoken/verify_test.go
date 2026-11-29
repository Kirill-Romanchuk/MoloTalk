package accesstoken_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/MoloTeam/MoloTalk/backend/internal/platform/accesstoken"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/clock"
)

func TestVerifyAuthTokenClaimsAndExpiration(t *testing.T) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "auth-public.pem")
	data := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	now := time.Unix(1_795_000_000, 0)
	clk := clock.NewManual(now)
	verify, err := accesstoken.Load(path, clk)
	if err != nil {
		t.Fatal(err)
	}
	const user = "01ARZ3NDEKTSV4RRFFQ69G5FA1"
	const session = "01ARZ3NDEKTSV4RRFFQ69G5FA2"
	expiration := now.Add(time.Minute)
	sign := func(key ed25519.PrivateKey, sid string) string {
		t.Helper()
		token, err := jwt.NewWithClaims(jwt.SigningMethodEdDSA, jwt.MapClaims{
			"sub": user, "sid": sid, "exp": expiration.Unix(),
		}).SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	valid := sign(private, session)
	got, err := verify(valid)
	if err != nil || got.UserID != user || got.SessionID != session || !got.ExpiresAt.Equal(expiration) {
		t.Fatalf("claims = %+v, err = %v", got, err)
	}
	_, foreign, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{"invalid", sign(foreign, session), sign(private, "invalid")} {
		if _, err := verify(token); err == nil {
			t.Fatal("accepted an invalid token")
		}
	}
	clk.Set(expiration)
	if _, err := verify(valid); err == nil {
		t.Fatal("accepted token at expiration")
	}
}
