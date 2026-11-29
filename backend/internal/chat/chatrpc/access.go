package chatrpc

import (
	"context"
	"fmt"

	"github.com/MoloTeam/MoloTalk/backend/internal/platform/accesstoken"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/clock"
)

// LoadTokenVerifier loads Auth's public key, so Chat can verify tokens without signing them.
func LoadTokenVerifier(path string, source clock.Clock) (VerifyToken, error) {
	verify, err := accesstoken.Load(path, source)
	if err != nil {
		return nil, fmt.Errorf("chat: CHAT_JWT_VERIFY_KEY_FILE: %w", err)
	}
	return func(_ context.Context, raw string) (string, error) {
		claims, err := verify(raw)
		return claims.UserID, err
	}, nil
}
