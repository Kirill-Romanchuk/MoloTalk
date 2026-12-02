// Package media owns the lifecycle and visibility of stored files.
package media

import (
	"context"
	"errors"
	"io"
	"path"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/MoloTeam/MoloTalk/backend/internal/platform/clock"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/idgen"
)

const (
	MaxAvatarBytes  = 5 * 1024 * 1024
	UploadTTL       = 15 * time.Minute
	DownloadTTL     = time.Hour
	ValidationTTL   = time.Minute
	OrphanGrace     = time.Hour
	AvatarPrefix    = "avatars/"
	CandidatePrefix = AvatarPrefix + "versions/"
	Uploading       = "UPLOADING"
	Validating      = "VALIDATING"
	Ready           = "READY"
	Rejected        = "REJECTED"
	Deleting        = "DELETING"
)

var (
	ErrInvalid      = errors.New("invalid avatar filename, format or size")
	ErrState        = errors.New("avatar is not available for this operation")
	ErrNotFound     = errors.New("avatar not found")
	ErrUnavailable  = errors.New("media temporarily unavailable")
	ErrUnsupported  = errors.New("attachment purpose is not supported")
	ErrObjectAbsent = errors.New("object does not exist")
)

type Attachment struct {
	ID, Owner, Status, Filename, ContentType string
	TempKey, ObjectKey, ThumbnailKey         string
	Size                                     int
	CreatedAt, ExpiresAt                     time.Time
}

type Upload struct {
	ID, URL   string
	ExpiresAt time.Time
}

type Download struct {
	URL       string
	ExpiresAt time.Time
}

type Attempt struct {
	ID, ObjectKey, ThumbnailKey string
	Until                       time.Time
}

type Removal struct {
	ID       string
	Keys     []string
	TempOnly bool
	Attempt  bool
}

type AttachmentRepository interface {
	Create(context.Context, Attachment) error
	Visible(context.Context, string, string) (Attachment, error)
	Claim(context.Context, string, string, Attempt, time.Time) (Attachment, error)
	Finish(context.Context, string, Attempt, string, time.Time) error
	Removals(context.Context, time.Time) ([]Removal, error)
	Removed(context.Context, Removal, time.Time) error
	KeepCandidate(context.Context, string) (bool, error)
}

type ObjectStorage interface {
	Sign(context.Context, string, string, string, time.Duration) (string, error)
	Open(context.Context, string) (io.ReadCloser, error)
	Write(context.Context, string, string, []byte) error
	Delete(context.Context, string) error
	WalkCandidates(context.Context, time.Time, func(string) error) error
}

type Deps struct {
	Attachments AttachmentRepository
	Objects     ObjectStorage
	Clock       clock.Clock
	IDs         idgen.IDGenerator
}

type Module struct {
	deps   Deps
	decode chan struct{}
}

func New(deps Deps) *Module { return &Module{deps: deps, decode: make(chan struct{}, 2)} }

func (m *Module) Prepare(ctx context.Context, owner, purpose, filename, contentType string, size int) (Upload, error) {
	if purpose != "AVATAR" {
		return Upload{}, ErrUnsupported
	}
	if size <= 0 || size > MaxAvatarBytes || !validFilename(filename) ||
		contentType != "image/jpeg" && contentType != "image/png" {
		return Upload{}, ErrInvalid
	}
	id, err := m.deps.IDs.NewID()
	if err != nil {
		return Upload{}, ErrUnavailable
	}
	now := m.deps.Clock.Now()
	a := Attachment{
		ID: id.String(), Owner: owner, Status: Uploading, Filename: filename, ContentType: contentType, Size: size,
		CreatedAt: now, ExpiresAt: now.Add(UploadTTL),
		TempKey: AvatarPrefix + "temp/" + id.String(), ObjectKey: AvatarPrefix + "reserved/" + id.String(),
	}
	if err := m.deps.Attachments.Create(ctx, a); err != nil {
		return Upload{}, err
	}
	url, err := m.deps.Objects.Sign(ctx, "PUT", a.TempKey, a.ContentType, a.ExpiresAt.Sub(m.deps.Clock.Now()))
	if err != nil {
		return Upload{}, err
	}
	return Upload{ID: a.ID, URL: url, ExpiresAt: a.ExpiresAt}, nil
}

func validFilename(name string) bool {
	if strings.TrimSpace(name) == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > 255 {
		return false
	}
	return !strings.ContainsAny(name, "/\\") && strings.IndexFunc(name, unicode.IsControl) == -1
}

func (m *Module) Complete(ctx context.Context, owner, id string) (Attachment, error) {
	token, err := m.deps.IDs.NewID()
	if err != nil {
		return Attachment{}, ErrUnavailable
	}
	now := m.deps.Clock.Now()
	prefix := CandidatePrefix + path.Join(id, token.String()) + "/"
	attempt := Attempt{ID: token.String(), ObjectKey: prefix + "original", ThumbnailKey: prefix + "thumbnail", Until: now.Add(ValidationTTL)}
	attachment, err := m.deps.Attachments.Claim(ctx, owner, id, attempt, now)
	if err != nil || attachment.Status == Ready {
		return attachment, err
	}

	// Storage and decode run outside the SQL transaction with a shorter deadline than the lease.
	work, cancel := context.WithTimeout(ctx, ValidationTTL/2)
	defer cancel()
	err = m.publish(work, attachment, attempt)
	status := Ready
	switch {
	case errors.Is(err, ErrInvalid):
		status = Rejected
	case err != nil:
		status = Uploading
	}
	save, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer stop()
	if finish := m.deps.Attachments.Finish(save, id, attempt, status, m.deps.Clock.Now()); finish != nil {
		return Attachment{}, finish
	}
	if err != nil {
		if status == Rejected {
			// The persisted temporary key will be checked again after the PUT URL expires.
			_ = m.deps.Objects.Delete(save, attachment.TempKey)
		}
		return Attachment{}, err
	}
	attachment.Status = Ready
	attachment.ObjectKey = attempt.ObjectKey
	attachment.ThumbnailKey = attempt.ThumbnailKey
	return attachment, nil
}

func (m *Module) publish(ctx context.Context, attachment Attachment, attempt Attempt) error {
	select {
	case m.decode <- struct{}{}:
		defer func() { <-m.decode }()
	case <-ctx.Done():
		return ErrUnavailable
	}
	body, err := m.deps.Objects.Open(ctx, attachment.TempKey)
	if errors.Is(err, ErrObjectAbsent) {
		return ErrState
	}
	if err != nil {
		return err
	}
	data, err := io.ReadAll(io.LimitReader(body, MaxAvatarBytes+1))
	_ = body.Close()
	if err != nil {
		return ErrUnavailable
	}
	if len(data) != attachment.Size || len(data) > MaxAvatarBytes {
		return ErrInvalid
	}
	thumb, err := thumbnail(data, attachment.ContentType)
	if err != nil {
		return err
	}
	if err := m.deps.Objects.Write(ctx, attempt.ObjectKey, attachment.ContentType, data); err != nil {
		return err
	}
	return m.deps.Objects.Write(ctx, attempt.ThumbnailKey, "image/png", thumb)
}

func (m *Module) Get(ctx context.Context, viewer, id string) (Attachment, error) {
	return m.deps.Attachments.Visible(ctx, viewer, id)
}

func (m *Module) Download(ctx context.Context, viewer, id string, preview bool) (Download, error) {
	a, err := m.Get(ctx, viewer, id)
	if err != nil {
		return Download{}, err
	}
	key := a.ObjectKey
	if preview {
		key = a.ThumbnailKey
	}
	if a.Status != Ready || key == "" {
		return Download{}, ErrState
	}
	expires := m.deps.Clock.Now().Add(DownloadTTL)
	url, err := m.deps.Objects.Sign(ctx, "GET", key, "", DownloadTTL)
	return Download{URL: url, ExpiresAt: expires}, err
}

func (m *Module) Cleanup(ctx context.Context) error {
	now := m.deps.Clock.Now()
	items, err := m.deps.Attachments.Removals(ctx, now)
	if err != nil {
		return err
	}
	var result error
	for _, item := range items {
		var removed error
		for _, key := range item.Keys {
			removed = errors.Join(removed, m.deps.Objects.Delete(ctx, key))
		}
		if removed == nil {
			removed = m.deps.Attachments.Removed(ctx, item, now)
		}
		result = errors.Join(result, removed)
	}
	return result
}

func (m *Module) ReconcileCandidates(ctx context.Context) error {
	return m.deps.Objects.WalkCandidates(ctx, m.deps.Clock.Now().Add(-2*ValidationTTL), func(key string) error {
		keep, err := m.deps.Attachments.KeepCandidate(ctx, key)
		if err != nil || keep {
			return err
		}
		return m.deps.Objects.Delete(ctx, key)
	})
}
