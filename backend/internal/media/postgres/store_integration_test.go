//go:build integration

package postgres_test

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/MoloTeam/MoloTalk/backend/internal/auth"
	authdb "github.com/MoloTeam/MoloTalk/backend/internal/auth/postgres"
	"github.com/MoloTeam/MoloTalk/backend/internal/media"
	"github.com/MoloTeam/MoloTalk/backend/internal/media/postgres"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/clock"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/idgen"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/migrations"
	"github.com/MoloTeam/MoloTalk/backend/internal/testenv"
)

const (
	owner  = "00000000000000000000000211"
	viewer = "00000000000000000000000212"
)

func TestMain(m *testing.M) {
	code := m.Run()
	testenv.Terminate()
	os.Exit(code)
}

type objects struct {
	mu         sync.Mutex
	data       map[string][]byte
	failDelete bool
	delay      func()
}

func (*objects) Sign(_ context.Context, _, key, _ string, _ time.Duration) (string, error) {
	return "https://objects.example.test/" + key, nil
}

func (s *objects) Open(_ context.Context, key string) (io.ReadCloser, error) {
	if s.delay != nil {
		s.delay()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	data, ok := s.data[key]
	if !ok {
		return nil, media.ErrObjectAbsent
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (s *objects) Write(_ context.Context, key, _ string, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data[key] = bytes.Clone(data)
	return nil
}

func (s *objects) Delete(_ context.Context, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failDelete {
		return media.ErrUnavailable
	}
	delete(s.data, key)
	return nil
}

func (s *objects) WalkCandidates(_ context.Context, _ time.Time, visit func(string) error) error {
	for key := range s.data {
		if strings.HasPrefix(key, media.CandidatePrefix) {
			if err := visit(key); err != nil {
				return err
			}
		}
	}
	return nil
}

type interrupted struct {
	*postgres.Store
	first bool
}

func (s *interrupted) Finish(ctx context.Context, id string, attempt media.Attempt, status string, now time.Time) error {
	if s.first && status == media.Ready {
		s.first = false
		return media.ErrUnavailable
	}
	return s.Store.Finish(ctx, id, attempt, status, now)
}

func avatarDatabase(t *testing.T) (*pgxpool.Pool, *clock.Manual) {
	t.Helper()
	ctx := t.Context()
	dsn := testenv.Shared(t).NewDatabaseDSN(t)
	if err := migrations.Run(ctx, dsn); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	clk := clock.NewManual(time.Unix(1780000000, 0))
	for id, username := range map[string]string{owner: "owner", viewer: "viewer"} {
		if _, err := pool.Exec(ctx, `INSERT INTO users (id, username, email, display_name, created_at)
			VALUES ($1,$2,$3,$2,$4)`, id, username, username+"@example.test", clk.Now()); err != nil {
			t.Fatal(err)
		}
	}
	return pool, clk
}

func fixturePNG(t *testing.T) []byte {
	t.Helper()
	var imageBytes bytes.Buffer
	if err := png.Encode(&imageBytes, image.NewRGBA(image.Rect(0, 0, 12, 12))); err != nil {
		t.Fatal(err)
	}
	return imageBytes.Bytes()
}

func TestAvatarRetriesCleanupAndCurrentProfileAccess(t *testing.T) {
	ctx := t.Context()
	pool, clk := avatarDatabase(t)
	repo := &interrupted{Store: postgres.New(pool), first: true}
	objectStore := &objects{data: make(map[string][]byte)}
	module := media.New(media.Deps{Attachments: repo, Objects: objectStore, Clock: clk, IDs: idgen.NewSystem(clk)})
	data := fixturePNG(t)
	upload, err := module.Prepare(ctx, owner, "AVATAR", "avatar.png", "image/png", len(data))
	if err != nil {
		t.Fatal(err)
	}
	pending, err := module.Get(ctx, owner, upload.ID)
	if err != nil || pending.Status != media.Uploading {
		t.Fatalf("pending status = %s: %v", pending.Status, err)
	}
	if _, err := module.Complete(ctx, viewer, upload.ID); !errors.Is(err, media.ErrNotFound) {
		t.Fatalf("foreign completion: %v", err)
	}
	if _, err := module.Complete(ctx, owner, upload.ID); !errors.Is(err, media.ErrState) {
		t.Fatalf("missing object: %v", err)
	}
	objectStore.data[pending.TempKey] = data
	if _, err := module.Complete(ctx, owner, upload.ID); !errors.Is(err, media.ErrUnavailable) {
		t.Fatalf("commit fault: %v", err)
	}
	if _, err := module.Complete(ctx, owner, upload.ID); !errors.Is(err, media.ErrState) {
		t.Fatalf("active claim allowed a second worker: %v", err)
	}
	clk.Advance(3 * media.ValidationTTL)
	ready, err := module.Complete(ctx, owner, upload.ID)
	if err != nil || ready.Status != media.Ready || !bytes.Equal(objectStore.data[ready.ObjectKey], data) ||
		len(objectStore.data[ready.ThumbnailKey]) == 0 {
		t.Fatalf("retry did not publish the verified original and thumbnail: %v", err)
	}
	objectStore.data[pending.TempKey] = []byte("later PUT")
	if repeated, err := module.Complete(ctx, owner, upload.ID); err != nil || repeated.ObjectKey != ready.ObjectKey ||
		!bytes.Equal(objectStore.data[ready.ObjectKey], data) {
		t.Fatalf("replayed temporary PUT modified a published attachment: %v", err)
	}
	if _, err := module.Download(ctx, viewer, upload.ID, true); !errors.Is(err, media.ErrNotFound) {
		t.Fatalf("unbound other-user avatar was exposed: %v", err)
	}
	if download, err := module.Download(ctx, owner, upload.ID, true); err != nil ||
		!download.ExpiresAt.Equal(clk.Now().Add(media.DownloadTTL)) {
		t.Fatalf("own READY thumbnail is not available: %v", err)
	}
	profiles := authdb.New(pool)
	patch := auth.ProfilePatch{AvatarAttachmentID: &upload.ID}
	if _, changed, err := profiles.UpdateProfile(ctx, owner, patch); err != nil || !changed {
		t.Fatalf("bind did not commit: %v", err)
	}
	if _, err := module.Download(ctx, viewer, upload.ID, true); err != nil {
		t.Fatalf("current avatar is not visible: %v", err)
	}
	clk.Advance(media.OrphanGrace + media.ValidationTTL)
	if err := module.Cleanup(ctx); err != nil || len(objectStore.data) != 2 {
		t.Fatalf("cleanup did not remove temporary and abandoned objects while retaining the current avatar: %v", err)
	}
	lateKey := media.CandidatePrefix + upload.ID + "/retired/original"
	objectStore.data[lateKey] = data
	if err := module.ReconcileCandidates(ctx); err != nil || len(objectStore.data) != 2 ||
		!bytes.Equal(objectStore.data[ready.ObjectKey], data) {
		t.Fatalf("reconciliation did not remove the late object while preserving the published version: %v", err)
	}
	if _, _, err := profiles.UpdateProfile(ctx, owner, auth.ProfilePatch{ClearAvatar: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := module.Download(ctx, viewer, upload.ID, true); !errors.Is(err, media.ErrNotFound) {
		t.Fatalf("old avatar link was issued: %v", err)
	}
	if err := module.Cleanup(ctx); err != nil {
		t.Fatal(err)
	}
	clk.Advance(media.OrphanGrace + time.Second)
	objectStore.failDelete = true
	if err := module.Cleanup(ctx); !errors.Is(err, media.ErrUnavailable) {
		t.Fatalf("cleanup didn't leave a durable retry: %v", err)
	}
	if _, _, err := profiles.UpdateProfile(ctx, owner, patch); !errors.Is(err, auth.ErrAvatarUnavailable) {
		t.Fatalf("DELETING attachment could be attached: %v", err)
	}
	objectStore.failDelete = false
	if err := module.Cleanup(ctx); err != nil || len(objectStore.data) != 0 {
		t.Fatalf("retry did not remove the old avatar: %v", err)
	}
}

func TestConcurrentCompleteAndRejectedContent(t *testing.T) {
	ctx := t.Context()
	pool, clk := avatarDatabase(t)
	started, release := make(chan struct{}), make(chan struct{})
	var blocked atomic.Bool
	objectStore := &objects{data: make(map[string][]byte), delay: func() {
		if blocked.CompareAndSwap(false, true) {
			close(started)
			<-release
		}
	}}
	module := media.New(media.Deps{Attachments: postgres.New(pool), Objects: objectStore, Clock: clk, IDs: idgen.NewSystem(clk)})
	data := fixturePNG(t)
	ticket, err := module.Prepare(ctx, owner, "AVATAR", "avatar.png", "image/png", len(data))
	if err != nil {
		t.Fatal(err)
	}
	a, err := module.Get(ctx, owner, ticket.ID)
	if err != nil {
		t.Fatal(err)
	}
	objectStore.data[a.TempKey] = data
	done := make(chan error, 1)
	go func() { _, err := module.Complete(ctx, owner, ticket.ID); done <- err }()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("worker didn't acquire the claim: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("worker didn't start")
	}
	_, second := module.Complete(ctx, owner, ticket.ID)
	close(release)
	if !errors.Is(second, media.ErrState) || <-done != nil {
		t.Fatalf("concurrent complete did not protect the claim: %v", second)
	}
	objectStore.delay = nil
	ticket, err = module.Prepare(ctx, owner, "AVATAR", "avatar.jpg", "image/jpeg", len(data))
	if err != nil {
		t.Fatal(err)
	}
	a, err = module.Get(ctx, owner, ticket.ID)
	if err != nil {
		t.Fatal(err)
	}
	objectStore.data[a.TempKey] = data
	if _, err := module.Complete(ctx, owner, ticket.ID); !errors.Is(err, media.ErrInvalid) {
		t.Fatalf("mismatched format: %v", err)
	}
	rejected, err := module.Get(ctx, owner, ticket.ID)
	if err != nil || rejected.Status != media.Rejected {
		t.Fatalf("invalid image wasn't rejected: %s %v", rejected.Status, err)
	}
}

func TestAvatarBindCompetesWithCleanup(t *testing.T) {
	ctx := t.Context()
	pool, clk := avatarDatabase(t)
	store := &objects{data: make(map[string][]byte)}
	module := media.New(media.Deps{Attachments: postgres.New(pool), Objects: store, Clock: clk, IDs: idgen.NewSystem(clk)})
	data := fixturePNG(t)
	ticket, err := module.Prepare(ctx, owner, "AVATAR", "avatar.png", "image/png", len(data))
	if err != nil {
		t.Fatal(err)
	}
	a, err := module.Get(ctx, owner, ticket.ID)
	if err != nil {
		t.Fatal(err)
	}
	store.data[a.TempKey] = data
	ready, err := module.Complete(ctx, owner, ticket.ID)
	if err != nil {
		t.Fatal(err)
	}
	clk.Advance(media.OrphanGrace + time.Second)
	profiles := authdb.New(pool)
	start := make(chan struct{})
	bind := make(chan error, 1)
	go func() {
		<-start
		_, _, err := profiles.UpdateProfile(ctx, owner, auth.ProfilePatch{AvatarAttachmentID: &ready.ID})
		bind <- err
	}()
	close(start)
	cleanupErr := module.Cleanup(ctx)
	bindErr := <-bind
	if cleanupErr != nil {
		t.Fatal(cleanupErr)
	}
	profile, err := profiles.Profile(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	_, exists := store.data[ready.ObjectKey]
	if bindErr == nil {
		if !exists || profile.AvatarAttachmentID == nil || *profile.AvatarAttachmentID != ready.ID {
			t.Fatal("successful binding lost the avatar")
		}
	} else if !errors.Is(bindErr, auth.ErrAvatarUnavailable) || exists || profile.AvatarAttachmentID != nil {
		t.Fatalf("cleanup left an invalid profile reference: %v", bindErr)
	}
}
