//go:build integration

package redisstore

import (
	"reflect"
	"testing"
	"time"

	redis "github.com/redis/go-redis/v9"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/MoloTeam/MoloTalk/backend/internal/presence"
)

func TestRedisLeasesAggregateExpireAndFenceDisconnect(t *testing.T) {
	ctx := t.Context()
	container, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        "redis:8.12.0-alpine@sha256:5af80107c1eeecb484a2269b80a26d12bfa6521787da4663bd9f19f60a163483",
			ExposedPorts: []string{"6379/tcp"}, WaitingFor: wait.ForLog("Ready to accept connections"),
		}, Started: true,
	})
	testcontainers.CleanupContainer(t, container)
	if err != nil {
		t.Fatal(err)
	}
	address, err := container.PortEndpoint(ctx, "6379/tcp", "")
	if err != nil {
		t.Fatal(err)
	}
	redisClient := redis.NewClient(&redis.Options{Addr: address})
	t.Cleanup(func() { redisClient.Close() })
	one, two := New(redisClient), New(redisClient)
	a := presence.Connection{UserID: "user", SessionID: "session", ConnectionID: "first"}
	b := presence.Connection{UserID: "user", SessionID: "session", ConnectionID: "second"}
	requireChange := func(want presence.Transition, apply func() (presence.Transition, error)) {
		t.Helper()
		got, err := apply()
		if err != nil || got != want {
			t.Fatalf("transition %d, want %d: %v", got, want, err)
		}
	}
	requireChange(presence.Online, func() (presence.Transition, error) { return one.Renew(ctx, a) })
	requireChange(presence.Unchanged, func() (presence.Transition, error) { return two.Renew(ctx, b) })
	requireChange(presence.Unchanged, func() (presence.Transition, error) { return one.Disconnect(ctx, a) })
	requireChange(presence.Unchanged, func() (presence.Transition, error) { return two.Renew(ctx, a) })
	checkOnline := func(want bool) {
		t.Helper()
		status, err := one.Online(ctx, []string{"user", "unknown"})
		if err != nil || !reflect.DeepEqual(status, []bool{want, false}) {
			t.Fatalf("status %v: %v", status, err)
		}
	}
	checkOnline(true)

	// Age the second lease at Redis instead of sleeping through the production TTL.
	now, err := redisClient.Time(ctx).Result()
	if err != nil {
		t.Fatal(err)
	}
	score := float64(now.Add(-time.Second).UnixMilli())
	if _, err := redisClient.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		pipe.ZAdd(ctx, prefix+"user:user", redis.Z{Score: score, Member: "session:second"})
		pipe.ZAdd(ctx, deadlines, redis.Z{Score: score, Member: "user:session:second"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	checkOnline(false)
	got, err := one.Expire(ctx, 128)
	if err != nil || !reflect.DeepEqual(got, []string{"user"}) {
		t.Fatalf("expired %v: %v", got, err)
	}
	if got, err := two.Expire(ctx, 128); err != nil || len(got) != 0 {
		t.Fatalf("duplicate expiry %v: %v", got, err)
	}
	requireChange(presence.Unchanged, func() (presence.Transition, error) { return two.Disconnect(ctx, b) })
}
