package api

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/MoloTeam/MoloTalk/backend/internal/auth"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/requestid"
)

func TestProfilePublisherLogsSafeReasonOnBrokerFailure(t *testing.T) {
	var output bytes.Buffer
	publisher := ProfilePublisher{conn: new(nats.Conn), logger: slog.New(slog.NewTextHandler(&output, nil))}
	ctx := requestid.WithContext(t.Context(), "profile-request")
	publisher.PublishProfile(ctx, auth.ProfileChange{
		ID: "01ARZ3NDEKTSV4RRFFQ69G5FA1", At: time.Now(),
		Profile: auth.Profile{ID: "01ARZ3NDEKTSV4RRFFQ69G5FA2", DisplayName: "Profile Test", Username: "testusername"},
	})
	line := output.String()
	if !strings.Contains(line, "request_id=profile-request") || !strings.Contains(line, "reason=profile_publish_failed") {
		t.Fatal("broker failure was not logged with the request ID and safe reason")
	}
	for _, value := range []string{"Profile Test", "testusername", "01ARZ3NDEKTSV4RRFFQ69G5FA2"} {
		if strings.Contains(line, value) {
			t.Fatal("broker error log contained profile data")
		}
	}
}
