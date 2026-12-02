package media

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/MoloTeam/MoloTalk/backend/internal/platform/clock"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/idgen"
)

type capturedAttachments struct {
	AttachmentRepository
	created Attachment
}

func (repo *capturedAttachments) Create(_ context.Context, a Attachment) error {
	repo.created = a
	return nil
}

type capturedObjects struct {
	ObjectStorage
	method, key, contentType string
	ttl                      time.Duration
}

func (obj *capturedObjects) Sign(_ context.Context, method, key, contentType string, ttl time.Duration) (string, error) {
	obj.method, obj.key, obj.contentType, obj.ttl = method, key, contentType, ttl
	return "https://storage.example.test", nil
}

func TestPrepareValidatesAvatarAndSignsOnlyTemporaryKey(t *testing.T) {
	now := time.Unix(1780000000, 0)
	repo, objects := &capturedAttachments{}, &capturedObjects{}
	ids := idgen.NewSequence(ulid.MustParse("00000000000000000000000211"))
	module := New(Deps{Attachments: repo, Objects: objects, Clock: clock.NewManual(now), IDs: ids})
	for _, tt := range []struct {
		name, purpose, filename, mime string
		size                          int
		want                          error
	}{
		{"missing", "AVATAR", "", "image/jpeg", 1, ErrInvalid},
		{"unsafe", "AVATAR", "folder\\avatar.png", "image/png", 1, ErrInvalid},
		{"wrong MIME", "AVATAR", "avatar.gif", "image/gif", 1, ErrInvalid},
		{"zero", "AVATAR", "avatar.png", "image/png", 0, ErrInvalid},
		{"too large", "AVATAR", "avatar.png", "image/png", MaxAvatarBytes + 1, ErrInvalid},
		{"message", "MESSAGE_ATTACHMENT", "avatar.png", "image/png", 1, ErrUnsupported},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := module.Prepare(t.Context(), "owner", tt.purpose, tt.filename, tt.mime, tt.size); !errors.Is(err, tt.want) {
				t.Fatalf("Prepare error = %v, want %v", err, tt.want)
			}
		})
	}
	if repo.created.ID != "" {
		t.Fatal("invalid prepare created an attachment")
	}
	link, err := module.Prepare(t.Context(), "owner", "AVATAR", "avatar.png", "image/png", MaxAvatarBytes)
	if err != nil || link.ID != repo.created.ID || !link.ExpiresAt.Equal(now.Add(UploadTTL)) ||
		repo.created.Status != Uploading || objects.method != "PUT" || objects.key != repo.created.TempKey ||
		objects.key == repo.created.ObjectKey || objects.contentType != "image/png" || objects.ttl != UploadTTL {
		t.Fatalf("prepare did not reserve and sign the expected temporary key: %v", err)
	}
}

func TestThumbnailChecksFullImageAndBounds(t *testing.T) {
	var input bytes.Buffer
	if err := png.Encode(&input, image.NewRGBA(image.Rect(0, 0, 512, 128))); err != nil {
		t.Fatal(err)
	}
	thumb, err := thumbnail(input.Bytes(), "image/png")
	if err != nil {
		t.Fatal(err)
	}
	preview, err := png.DecodeConfig(bytes.NewReader(thumb))
	if err != nil || preview.Width != 256 || preview.Height != 64 {
		t.Fatalf("incorrect thumbnail bounds: %+v, %v", preview, err)
	}
	if _, err := thumbnail(input.Bytes(), "image/jpeg"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("wrong MIME not rejected: %v", err)
	}
	if _, err := thumbnail(input.Bytes()[:input.Len()/2], "image/png"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("truncated image not rejected: %v", err)
	}
	input.Reset()
	if err := png.Encode(&input, image.NewRGBA(image.Rect(0, 0, 8193, 1))); err != nil {
		t.Fatal(err)
	}
	if _, err := thumbnail(input.Bytes(), "image/png"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("oversized dimensions not rejected: %v", err)
	}
}
