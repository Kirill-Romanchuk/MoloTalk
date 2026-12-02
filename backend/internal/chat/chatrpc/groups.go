package chatrpc

import (
	"context"

	v1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1"
	"github.com/MoloTeam/MoloTalk/backend/internal/chat"
)

func (h *DialogHandler) CreateGroupChat(ctx context.Context, req *v1.CreateGroupChatRequest) (*v1.CreateGroupChatResponse, error) {
	actor, err := h.actor(ctx)
	if err != nil {
		return nil, err
	}
	dialog, err := h.service.CreateGroupChat(ctx, chat.CreateGroupCommand{
		ActorID: actor, RequestID: req.GetClientRequestId(), Name: req.GetName(), MemberIDs: req.GetMemberIds(),
	})
	if err != nil {
		return nil, dialogError(err)
	}
	return &v1.CreateGroupChatResponse{Chat: dialogView(dialog)}, nil
}

func (h *DialogHandler) AddGroupMember(ctx context.Context, req *v1.AddGroupMemberRequest) (*v1.AddGroupMemberResponse, error) {
	actor, err := h.actor(ctx)
	if err != nil {
		return nil, err
	}
	dialog, err := h.service.AddGroupMember(ctx, req.GetChatId(), actor, req.GetUserId())
	if err != nil {
		return nil, dialogError(err)
	}
	return &v1.AddGroupMemberResponse{Chat: dialogView(dialog)}, nil
}

func (h *DialogHandler) RemoveGroupMember(ctx context.Context, req *v1.RemoveGroupMemberRequest) (*v1.RemoveGroupMemberResponse, error) {
	actor, err := h.actor(ctx)
	if err != nil {
		return nil, err
	}
	dialog, err := h.service.RemoveGroupMember(ctx, req.GetChatId(), actor, req.GetUserId())
	if err != nil {
		return nil, dialogError(err)
	}
	return &v1.RemoveGroupMemberResponse{Chat: dialogView(dialog)}, nil
}

func (h *DialogHandler) SetGroupMemberRole(ctx context.Context, req *v1.SetGroupMemberRoleRequest) (*v1.SetGroupMemberRoleResponse, error) {
	actor, err := h.actor(ctx)
	if err != nil {
		return nil, err
	}
	var role string
	switch req.GetRole() {
	case v1.GroupMemberRole_GROUP_MEMBER_ROLE_ADMIN:
		role = chat.RoleAdmin
	case v1.GroupMemberRole_GROUP_MEMBER_ROLE_MEMBER:
		role = chat.RoleMember
	default:
		return nil, dialogError(chat.ErrInvalidDialogInput)
	}
	dialog, err := h.service.SetGroupMemberRole(ctx, req.GetChatId(), actor, req.GetUserId(), role)
	if err != nil {
		return nil, dialogError(err)
	}
	return &v1.SetGroupMemberRoleResponse{Chat: dialogView(dialog)}, nil
}

func (h *DialogHandler) LeaveGroup(ctx context.Context, req *v1.LeaveGroupRequest) (*v1.LeaveGroupResponse, error) {
	actor, err := h.actor(ctx)
	if err != nil {
		return nil, err
	}
	exit, err := h.service.LeaveGroup(ctx, req.GetChatId(), actor)
	if err != nil {
		return nil, dialogError(err)
	}
	return &v1.LeaveGroupResponse{Closed: exit.Closed, NewOwnerId: exit.NewOwnerID}, nil
}
