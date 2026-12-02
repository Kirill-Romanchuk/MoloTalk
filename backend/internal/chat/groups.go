package chat

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	ErrGroupFull      = errors.New("group member limit reached")
	ErrGroupRequired  = errors.New("operation requires an open group")
	ErrGroupForbidden = errors.New("group role does not allow the operation")
	ErrGroupConflict  = errors.New("group creation key already used")
)

const (
	groupMemberLimit = 100
	RoleOwner        = "OWNER"
	RoleAdmin        = "ADMIN"
	RoleMember       = "MEMBER"
)

type CreateGroupCommand struct {
	ActorID, RequestID, Name string
	MemberIDs                []string
}

type GroupCreation struct {
	CreateGroupCommand
	ID, Hash  string
	CreatedAt time.Time
}

type GroupState struct {
	Kind, OwnerID string
	Closed        bool
	Members       []Member
}

type GroupExit struct {
	Closed     bool
	NewOwnerID *string
}

type GroupRepository interface {
	CreateGroup(context.Context, GroupCreation) (dialog Dialog, created bool, err error)
}

// GroupUnitOfWork serializes changes with message and receipt writes to the same channel.
type GroupUnitOfWork interface {
	WithinGroup(context.Context, string, func(GroupTransaction, GroupState) error) error
}

type GroupTransaction interface {
	AddMember(context.Context, string, time.Time) error
	RemoveMember(context.Context, string) error
	SetRole(context.Context, string, string) error
	SetOwner(context.Context, *string, *time.Time) error
	GetDialog(context.Context, string) (Dialog, error)
}

type GroupEvent struct {
	ChatID, MemberID, FormerMemberID string
	Dialog                           *Dialog
	ChatEventID, MembershipEventID   string
	At                               time.Time
}

type GroupEvents interface {
	PublishGroup(context.Context, GroupEvent) error
}

func (m *Module) CreateGroupChat(ctx context.Context, command CreateGroupCommand) (Dialog, error) {
	if !validDialogID(command.ActorID) || !validDialogID(command.RequestID) ||
		strings.TrimSpace(command.Name) == "" || utf8.RuneCountInString(command.Name) > 100 ||
		strings.ContainsRune(command.Name, 0) || !utf8.ValidString(command.Name) {
		return Dialog{}, ErrInvalidDialogInput
	}
	members := make([]string, 0)
	seen := map[string]bool{command.ActorID: true}
	for _, id := range command.MemberIDs {
		if !validDialogID(id) {
			return Dialog{}, ErrInvalidDialogInput
		}
		if !seen[id] {
			members = append(members, id)
			seen[id] = true
		}
		if len(seen) > groupMemberLimit {
			return Dialog{}, ErrGroupFull
		}
	}
	slices.Sort(members)
	command.MemberIDs = members
	if m.deps.Groups == nil || m.deps.Clock == nil || m.deps.IDs == nil {
		return Dialog{}, ErrDialogUnavailable
	}
	id, err := m.deps.IDs.NewID()
	if err != nil {
		return Dialog{}, ErrDialogUnavailable
	}
	// All fields are strings or slices of strings, which always have a JSON encoding.
	canonical, _ := json.Marshal(command)
	hash := sha256.Sum256(canonical)
	dialog, created, err := m.deps.Groups.CreateGroup(ctx, GroupCreation{
		CreateGroupCommand: command, ID: id.String(), Hash: hex.EncodeToString(hash[:]), CreatedAt: m.deps.Clock.Now(),
	})
	if err == nil && created {
		m.publishGroup(ctx, GroupEvent{ChatID: dialog.ID, Dialog: &dialog})
	}
	return dialog, err
}

func (m *Module) AddGroupMember(ctx context.Context, chatID, actorID, userID string) (Dialog, error) {
	if !validDialogID(userID) {
		return Dialog{}, ErrInvalidDialogInput
	}
	return m.changeGroup(ctx, chatID, actorID, userID, false, func(tx GroupTransaction, group GroupState, actor string) (bool, error) {
		if actor != RoleOwner && actor != RoleAdmin {
			return false, ErrGroupForbidden
		}
		if group.role(userID) != "" {
			return false, nil
		}
		if len(group.Members) >= groupMemberLimit {
			return false, ErrGroupFull
		}
		return true, tx.AddMember(ctx, userID, m.deps.Clock.Now())
	})
}

func (m *Module) RemoveGroupMember(ctx context.Context, chatID, actorID, userID string) (Dialog, error) {
	if !validDialogID(userID) || actorID == userID {
		return Dialog{}, ErrInvalidDialogInput
	}
	return m.changeGroup(ctx, chatID, actorID, userID, true, func(tx GroupTransaction, group GroupState, actor string) (bool, error) {
		target := group.role(userID)
		if actor != RoleOwner && actor != RoleAdmin || target == RoleOwner || actor == RoleAdmin && target == RoleAdmin {
			return false, ErrGroupForbidden
		}
		if target == "" {
			return false, ErrDialogNotFound
		}
		return true, tx.RemoveMember(ctx, userID)
	})
}

func (m *Module) SetGroupMemberRole(ctx context.Context, chatID, actorID, userID, role string) (Dialog, error) {
	if !validDialogID(userID) || actorID == userID || role != RoleAdmin && role != RoleMember {
		return Dialog{}, ErrInvalidDialogInput
	}
	return m.changeGroup(ctx, chatID, actorID, "", false, func(tx GroupTransaction, group GroupState, actor string) (bool, error) {
		if actor != RoleOwner {
			return false, ErrGroupForbidden
		}
		target := group.role(userID)
		if target == "" {
			return false, ErrDialogNotFound
		}
		if target == role {
			return false, nil
		}
		return true, tx.SetRole(ctx, userID, role)
	})
}

func (m *Module) changeGroup(
	ctx context.Context, chatID, actorID, memberID string, removed bool,
	apply func(GroupTransaction, GroupState, string) (bool, error),
) (Dialog, error) {
	var dialog Dialog
	var changed bool
	err := m.withGroup(ctx, chatID, actorID, func(tx GroupTransaction, group GroupState, role string) error {
		var err error
		changed, err = apply(tx, group, role)
		if err != nil {
			return err
		}
		dialog, err = tx.GetDialog(ctx, actorID)
		return err
	})
	if err == nil && changed {
		event := GroupEvent{ChatID: chatID, MemberID: memberID, Dialog: &dialog}
		if removed {
			event.FormerMemberID = memberID
		}
		m.publishGroup(ctx, event)
	}
	return dialog, err
}

func (m *Module) LeaveGroup(ctx context.Context, chatID, actorID string) (GroupExit, error) {
	var exit GroupExit
	event := GroupEvent{ChatID: chatID, MemberID: actorID, FormerMemberID: actorID}
	err := m.withGroup(ctx, chatID, actorID, func(tx GroupTransaction, group GroupState, role string) error {
		remaining := slices.DeleteFunc(slices.Clone(group.Members), func(member Member) bool { return member.ID == actorID })
		if role == RoleOwner {
			if len(remaining) == 0 {
				at := m.deps.Clock.Now()
				if err := tx.SetOwner(ctx, nil, &at); err != nil {
					return err
				}
				exit.Closed = true
			} else {
				successor, err := m.successor(remaining)
				if err != nil {
					return err
				}
				if err := tx.SetOwner(ctx, &successor, nil); err != nil {
					return err
				}
				exit.NewOwnerID = &successor
			}
		}
		if err := tx.RemoveMember(ctx, actorID); err != nil {
			return err
		}
		if len(remaining) > 0 {
			dialog, err := tx.GetDialog(ctx, remaining[0].ID)
			if err != nil {
				return err
			}
			event.Dialog = &dialog
		}
		return nil
	})
	if err == nil {
		m.publishGroup(ctx, event)
	}
	return exit, err
}

func (m *Module) successor(members []Member) (string, error) {
	var admin *Member
	for i := range members {
		member := &members[i]
		if member.Role == RoleAdmin && (admin == nil || member.JoinedAt.Before(admin.JoinedAt) ||
			member.JoinedAt.Equal(admin.JoinedAt) && member.ID < admin.ID) {
			admin = member
		}
	}
	if admin != nil {
		return admin.ID, nil
	}
	if m.deps.Chooser == nil {
		return "", ErrDialogUnavailable
	}
	candidates := make([]string, 0, len(members))
	for _, member := range members {
		candidates = append(candidates, member.ID)
	}
	slices.Sort(candidates)
	id, err := m.deps.Chooser.Choose(candidates)
	if err != nil || !slices.Contains(candidates, id) {
		return "", ErrDialogUnavailable
	}
	return id, nil
}

func (m *Module) withGroup(ctx context.Context, chatID, actorID string, apply func(GroupTransaction, GroupState, string) error) error {
	if !validDialogID(chatID) || !validDialogID(actorID) {
		return ErrInvalidDialogInput
	}
	if m.deps.UnitOfWork == nil || m.deps.Clock == nil {
		return ErrDialogUnavailable
	}
	return m.deps.UnitOfWork.WithinGroup(ctx, chatID, func(tx GroupTransaction, group GroupState) error {
		role := group.role(actorID)
		if role == "" {
			return ErrDialogNotFound
		}
		if group.Kind != "GROUP" || group.Closed {
			return ErrGroupRequired
		}
		return apply(tx, group, role)
	})
}

func (g GroupState) role(id string) string {
	for _, member := range g.Members {
		if member.ID == id {
			if g.OwnerID == id {
				return RoleOwner
			}
			return member.Role
		}
	}
	return ""
}

func (m *Module) publishGroup(ctx context.Context, change GroupEvent) {
	if m.deps.GroupEvents == nil || m.deps.IDs == nil {
		return
	}
	change.At = m.deps.Clock.Now()
	if change.Dialog != nil {
		if id, err := m.deps.IDs.NewID(); err == nil {
			change.ChatEventID = id.String()
		}
	}
	if change.MemberID != "" {
		if id, err := m.deps.IDs.NewID(); err == nil {
			change.MembershipEventID = id.String()
		}
	}
	publish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 150*time.Millisecond)
	defer cancel()
	_ = m.deps.GroupEvents.PublishGroup(publish, change)
}
