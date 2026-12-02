//go:build integration

package postgres_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/MoloTeam/MoloTalk/backend/internal/media"
	"github.com/MoloTeam/MoloTalk/backend/internal/media/postgres"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/idgen"
)

type chatAccess func(string, string, string) bool

func (check chatAccess) AllowsAttachment(_ context.Context, user, channel, attachment string) (bool, error) {
	return check(user, channel, attachment), nil
}

func TestMessageUploadChecksDeclaredAndActualSizeAtLimit(t *testing.T) {
	ctx := t.Context()
	pool, clk := avatarDatabase(t)
	store := postgres.New(pool)
	blob := &objects{data: make(map[string][]byte)}
	module := media.New(media.Deps{
		Attachments: store, MessageFiles: store, Objects: blob, Clock: clk, IDs: idgen.NewSystem(clk),
	})
	const mime = "application/pdf"
	prepare := func(size int) media.Attachment {
		t.Helper()
		ticket, err := module.Prepare(ctx, owner, media.MessagePurpose, "document.pdf", mime, size)
		if err != nil {
			t.Fatal(err)
		}
		attachment, err := module.Get(ctx, owner, ticket.ID)
		if err != nil {
			t.Fatal(err)
		}
		return attachment
	}
	if _, err := module.Prepare(ctx, owner, media.MessagePurpose, "document.pdf", mime, media.MaxMessageBytes+1); !errors.Is(err, media.ErrInvalid) {
		t.Fatalf("declared excess: %v", err)
	}
	boundary := prepare(media.MaxMessageBytes)
	const header = "%PDF-1.4\n%"
	const xrefOffset = media.MaxMessageBytes - 90
	tail := fmt.Sprintf("xref\n0 1\n0000000000 65535 f \ntrailer\n<< /Size 1 >>\nstartxref\n%d\n%%%%EOF\n", xrefOffset)
	data := bytes.Repeat([]byte{' '}, media.MaxMessageBytes)
	copy(data, header)
	data[xrefOffset-1] = '\n'
	copy(data[xrefOffset:], tail)
	blob.data[boundary.TempKey] = data
	ready, err := module.Complete(ctx, owner, boundary.ID)
	if err != nil || ready.Status != media.Ready || ready.Size != media.MaxMessageBytes || ready.ThumbnailKey != "" {
		t.Fatalf("exact limit rejected or given image metadata: %+v, %v", ready, err)
	}
	overflow := prepare(media.MaxMessageBytes)
	blob.data[overflow.TempKey] = append(data, ' ')
	if _, err := module.Complete(ctx, owner, overflow.ID); !errors.Is(err, media.ErrInvalid) {
		t.Fatalf("actual excess: %v", err)
	}
	rejected, err := module.Get(ctx, owner, overflow.ID)
	if err != nil || rejected.Status != media.Rejected || len(blob.data[overflow.TempKey]) != 0 {
		t.Fatalf("rejected file was not cleaned: %+v, %v", rejected, err)
	}
}

func TestMessageReservationsProtectObjectsAndFenceCompetingCommands(t *testing.T) {
	ctx := t.Context()
	pool, clk := avatarDatabase(t)
	store := postgres.New(pool)
	blob := &objects{data: make(map[string][]byte)}
	const channel = "00000000000000000000000300"
	if _, err := pool.Exec(ctx, `INSERT INTO channels (id, created_by_id, kind, direct_pair_key, created_at)
		VALUES ($1,$2,'DIRECT','message-file-test',$3)`, channel, owner, clk.Now()); err != nil {
		t.Fatal(err)
	}
	allowed := true
	module := media.New(media.Deps{Attachments: store, MessageFiles: store, Reservations: store,
		Objects: blob, Clock: clk, IDs: idgen.NewSystem(clk), Chat: chatAccess(func(user, chatID, _ string) bool {
			return allowed && user == viewer && chatID == channel
		})})
	data := fixturePNG(t)
	upload := func() media.Attachment {
		t.Helper()
		ticket, err := module.Prepare(ctx, owner, media.MessagePurpose, "file.png", "image/png", len(data))
		if err != nil {
			t.Fatal(err)
		}
		attachment, err := module.Get(ctx, owner, ticket.ID)
		if err != nil {
			t.Fatal(err)
		}
		blob.data[attachment.TempKey] = data
		ready, err := module.Complete(ctx, owner, ticket.ID)
		if err != nil || ready.Status != media.Ready || ready.ThumbnailKey == "" {
			t.Fatalf("complete: %+v, %v", ready, err)
		}
		return ready
	}
	file, spare := upload(), upload()
	if _, err := module.Download(ctx, viewer, file.ID, false); !errors.Is(err, media.ErrNotFound) {
		t.Fatalf("foreign unbound download: %v", err)
	}
	if _, err := module.Download(ctx, owner, spare.ID, false); err != nil {
		t.Fatalf("own download: %v", err)
	}
	const released = "00000000000000000000000301"
	if err := module.Resolve(ctx, released, false); err != nil {
		t.Fatal(err)
	}
	if _, err := module.Reserve(ctx, media.Reservation{ID: released, ChatID: channel,
		AuthorID: owner, AttachmentIDs: []string{file.ID}}); !errors.Is(err, media.ErrState) {
		t.Fatalf("late reserve after release: %v", err)
	}
	bad := media.Reservation{ID: "00000000000000000000000302", ChatID: channel,
		AuthorID: owner, AttachmentIDs: []string{file.ID, released}}
	if _, err := module.Reserve(ctx, bad); !errors.Is(err, media.ErrState) {
		t.Fatalf("partial set accepted: %v", err)
	}
	results := make(chan error, 2)
	ids := []string{"00000000000000000000000303", "00000000000000000000000304"}
	winner := make(chan media.Reservation, 2)
	for _, id := range ids {
		go func() {
			candidate := media.Reservation{ID: id, ChatID: channel, AuthorID: owner, AttachmentIDs: []string{file.ID}}
			_, err := module.Reserve(ctx, candidate)
			if err == nil {
				winner <- candidate
			}
			results <- err
		}()
	}
	first, second := <-results, <-results
	if (first == nil) == (second == nil) ||
		(first != nil && !errors.Is(first, media.ErrState)) ||
		(second != nil && !errors.Is(second, media.ErrState)) {
		t.Fatalf("competing reservations returned %v and %v", first, second)
	}
	command := <-winner
	if _, err := module.Download(ctx, owner, file.ID, false); !errors.Is(err, media.ErrNotFound) {
		t.Fatalf("reserved file access: %v", err)
	}
	clk.Advance(media.OrphanGrace + 500*time.Millisecond)
	if err := module.Cleanup(ctx); err != nil {
		t.Fatal(err)
	}
	if len(blob.data[file.ObjectKey]) == 0 || len(blob.data[spare.ObjectKey]) == 0 {
		t.Fatal("cleanup removed a reservation or a file with unexpired protection")
	}
	for range 2 {
		if err := module.Resolve(ctx, command.ID, true); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := module.Download(ctx, viewer, file.ID, true); err != nil {
		t.Fatal(err)
	}
	allowed = false
	if _, err := module.Download(ctx, viewer, file.ID, false); !errors.Is(err, media.ErrNotFound) {
		t.Fatalf("revoked download: %v", err)
	}
	clk.Advance(time.Minute)
	if err := module.Cleanup(ctx); err != nil {
		t.Fatal(err)
	}
	if len(blob.data[file.ObjectKey]) == 0 || len(blob.data[spare.ObjectKey]) != 0 {
		t.Fatal("cleanup did not preserve the link and remove the expired orphan")
	}
}
