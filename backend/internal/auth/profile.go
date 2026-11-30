package auth

import (
	"context"
	"errors"
	"time"
)

var (
	ErrAvatarUpdateUnavailable = errors.New("auth: avatar update unavailable")
	ErrInvalidCurrentPassword  = &InvalidInputError{Message: "current_password: incorrect password"}
)

type ProfilePatch struct {
	DisplayName        *string
	AvatarAttachmentID *string
	ClearAvatar        bool
}

type PasswordInput struct {
	Current      string
	New          string
	Confirmation string
}

type ProfileSettingsRepository interface {
	UpdateDisplayName(ctx context.Context, accountID, name string) (Profile, bool, error)
	PasswordHash(ctx context.Context, accountID string) (string, error)
	ChangePassword(ctx context.Context, claims Claims, oldHash, newHash string, now func() time.Time) error
}

type ProfileChange struct {
	ID      string
	At      time.Time
	Profile Profile
}

type ProfilePublisher interface {
	PublishProfile(context.Context, ProfileChange)
}

func (m *Module) UpdateProfile(ctx context.Context, claims Claims, patch ProfilePatch) (Profile, error) {
	if patch.AvatarAttachmentID != nil && patch.ClearAvatar {
		return Profile{}, &InvalidInputError{Message: "avatar_attachment_id and clear_avatar are mutually exclusive"}
	}
	if patch.AvatarAttachmentID != nil || patch.ClearAvatar {
		return Profile{}, ErrAvatarUpdateUnavailable
	}
	if patch.DisplayName == nil {
		return m.GetMe(ctx, claims)
	}
	if err := ValidateDisplayName(*patch.DisplayName); err != nil {
		return Profile{}, err
	}

	var eventID string
	if m.deps.ProfileEvents != nil {
		id, err := m.deps.IDs.NewID()
		if err != nil {
			return Profile{}, err
		}
		eventID = id.String()
	}
	profile, changed, err := m.deps.ProfileSettings.UpdateDisplayName(ctx, claims.AccountID, *patch.DisplayName)
	if err != nil {
		return Profile{}, err
	}
	if changed && m.deps.ProfileEvents != nil {
		m.deps.ProfileEvents.PublishProfile(ctx, ProfileChange{ID: eventID, At: m.deps.Clock.Now().UTC(), Profile: profile})
	}
	return profile, nil
}

func (m *Module) ChangePassword(ctx context.Context, claims Claims, input PasswordInput) error {
	active, err := m.deps.SessionReader.IsSessionActive(ctx, claims, m.deps.Clock.Now().UTC())
	if err != nil {
		return err
	}
	if !active {
		return ErrUnauthenticated
	}
	if input.New != input.Confirmation {
		return &InvalidInputError{Message: "new_password_confirmation: passwords do not match"}
	}
	if violations := CheckPassword(input.New); len(violations) != 0 {
		return &PasswordPolicyError{Violations: violations}
	}
	hash, err := m.deps.ProfileSettings.PasswordHash(ctx, claims.AccountID)
	if err != nil {
		return err
	}
	valid, err := m.deps.Hasher.Verify(ctx, input.Current, hash)
	if err != nil {
		return err
	}
	if !valid {
		return ErrInvalidCurrentPassword
	}
	if input.New == input.Current {
		return &InvalidInputError{Message: "new_password: must differ from the current password"}
	}
	newHash, err := m.deps.Hasher.Hash(ctx, input.New)
	if err != nil {
		return err
	}
	return m.deps.ProfileSettings.ChangePassword(ctx, claims, hash, newHash, m.deps.Clock.Now)
}
