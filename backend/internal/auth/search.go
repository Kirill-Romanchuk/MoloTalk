package auth

import "context"

const defaultSearchLimit = 20

// SearchResult содержит публичную часть профиля, доступную в поиске.
type SearchResult struct {
	ID                 string
	Username           string
	DisplayName        string
	AvatarAttachmentID *string
}

// UserSearchRepository ищет публичные профили, исключая вызывающего.
type UserSearchRepository interface {
	SearchUsers(ctx context.Context, callerID, query string, limit int32) ([]SearchResult, error)
}

// SearchUsers ищет другие аккаунты для уже аутентифицированного пользователя.
func (m *Module) SearchUsers(ctx context.Context, callerID, query string, requestedLimit *int32) ([]SearchResult, error) {
	limit := int32(defaultSearchLimit)
	if requestedLimit != nil {
		limit = *requestedLimit
	}
	return m.deps.Search.SearchUsers(ctx, callerID, query, limit)
}
