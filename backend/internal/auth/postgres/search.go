package postgres

import (
	"context"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/MoloTeam/MoloTalk/backend/internal/auth"
)

// SearchUsers выбирает публичные поля профилей для уже проверенного пользователя.
func (s *Store) SearchUsers(ctx context.Context, callerID, query string, limit int32) ([]auth.SearchResult, error) {
	// PostgreSQL text не может хранить NUL, поэтому совпадений заведомо нет.
	if strings.IndexByte(query, 0) >= 0 {
		return nil, nil
	}

	pattern := `\m` + regexp.QuoteMeta(query)
	rows, err := s.pool.Query(ctx, `
		SELECT id, display_name, avatar_attachment_id
		FROM users
		WHERE id <> $1
		  AND (identifier = lower($2) OR display_name ~* $3)
		ORDER BY id ASC
		LIMIT $4
	`, callerID, query, pattern, limit)
	if err != nil {
		return nil, databaseError(ctx, err)
	}
	defer rows.Close()

	var results []auth.SearchResult
	for rows.Next() {
		var result auth.SearchResult
		var avatar pgtype.Text
		if err := rows.Scan(&result.ID, &result.DisplayName, &avatar); err != nil {
			return nil, databaseError(ctx, err)
		}
		if avatar.Valid {
			result.AvatarAttachmentID = &avatar.String
		}
		results = append(results, result)
	}
	if err := rows.Err(); err != nil {
		return nil, databaseError(ctx, err)
	}
	return results, nil
}
