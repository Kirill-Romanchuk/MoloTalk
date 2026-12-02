package postgres

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/MoloTeam/MoloTalk/backend/internal/media"
)

const referenced = `EXISTS (SELECT 1 FROM users u WHERE u.avatar_attachment_id = a.id)`

// Removals records deletion eligibility before touching S3. Auth takes the same attachment lock before linking.
func (s *Store) Removals(ctx context.Context, now time.Time) ([]media.Removal, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, dbError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	cutoff, expired := now.Add(-media.OrphanGrace), now.Add(-media.ValidationTTL)
	rows, err := tx.Query(ctx, `
		SELECT a.id::text, a.purpose, a.status, COALESCE(a.temp_object_key,''), a.object_key,
			COALESCE(a.thumbnail_key,''), a.avatar_unlinked_at, a.upload_expires_at
		FROM attachments a WHERE
			a.status = 'DELETING' OR
			(a.upload_expires_at <= $1 AND (a.avatar_lease_until IS NULL OR a.avatar_lease_until <= $2)
			 AND (a.status <> 'READY' OR a.temp_object_key IS NOT NULL)) OR
			(a.purpose = 'AVATAR' AND a.status = 'READY' AND (
				(a.avatar_unlinked_at IS NULL AND NOT `+referenced+`) OR
				(a.avatar_unlinked_at IS NOT NULL AND (`+referenced+` OR a.avatar_unlinked_at <= $3))
			)) OR
			(a.purpose = 'MESSAGE_ATTACHMENT' AND a.status = 'READY' AND
			 a.message_reservation_id IS NULL AND a.channel_id IS NULL AND a.completed_at <= $3 AND
			 (a.message_download_until IS NULL OR a.message_download_until <= $2))
		ORDER BY a.upload_expires_at, a.id LIMIT 50 FOR UPDATE OF a SKIP LOCKED`, expired, now, cutoff)
	if err != nil {
		return nil, dbError(err)
	}
	type candidate struct {
		id, purpose, status, temp, object, thumbnail string
		unlinked                                     *time.Time
		expires                                      time.Time
	}
	candidates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (candidate, error) {
		var c candidate
		err := row.Scan(&c.id, &c.purpose, &c.status, &c.temp, &c.object, &c.thumbnail, &c.unlinked, &c.expires)
		return c, err
	})
	if err != nil {
		return nil, dbError(err)
	}
	var result []media.Removal
	for _, c := range candidates {
		deleting := c.status == media.Deleting || c.status != media.Ready && !c.expires.After(expired)
		if c.status == media.Ready && c.purpose == media.MessagePurpose {
			// A temporary-object candidate may still be linked, reserved, or protected by a GET.
			if err := tx.QueryRow(ctx, `SELECT message_reservation_id IS NULL AND channel_id IS NULL AND
				completed_at IS NOT NULL AND completed_at <= $2 AND
				(message_download_until IS NULL OR message_download_until <= $3)
				FROM attachments WHERE id = $1`, c.id, cutoff, now).Scan(&deleting); err != nil {
				return nil, dbError(err)
			}
		}
		if c.status == media.Ready && c.purpose == media.AvatarPurpose {
			// A separate statement observes profile updates that committed before the lock was acquired.
			var linked bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE avatar_attachment_id = $1)`, c.id).Scan(&linked); err != nil {
				return nil, dbError(err)
			}
			switch {
			case linked && c.unlinked != nil:
				_, err = tx.Exec(ctx, `UPDATE attachments SET avatar_unlinked_at = NULL WHERE id = $1`, c.id)
			case !linked && c.unlinked == nil:
				_, err = tx.Exec(ctx, `UPDATE attachments SET avatar_unlinked_at = $2 WHERE id = $1`, c.id, now)
			case !linked:
				deleting = !c.unlinked.After(cutoff)
			}
			if err != nil {
				return nil, dbError(err)
			}
		}
		if deleting {
			if _, err := tx.Exec(ctx, `UPDATE attachments SET status = 'DELETING',
				avatar_lease_id = NULL, avatar_lease_until = NULL WHERE id = $1`, c.id); err != nil {
				return nil, dbError(err)
			}
			result = append(result, media.Removal{ID: c.id, Keys: mediaKeys(c.temp, c.object, c.thumbnail)})
		} else if c.status == media.Ready && !c.expires.After(expired) && c.temp != "" {
			result = append(result, media.Removal{ID: c.id, TempOnly: true, Keys: mediaKeys(c.temp)})
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, dbError(err)
	}
	rows, err = s.pool.Query(ctx, `SELECT v.id::text, v.object_key, v.thumbnail_key FROM avatar_validation_attempts v
		JOIN attachments a ON a.id = v.attachment_id
		WHERE cleanup_after <= $1 AND v.id IS DISTINCT FROM a.avatar_lease_id AND v.object_key <> a.object_key
		ORDER BY cleanup_after, v.id LIMIT 50`, now)
	if err != nil {
		return result, dbError(err)
	}
	attempts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (media.Removal, error) {
		var id, object, thumbnail string
		err := row.Scan(&id, &object, &thumbnail)
		return media.Removal{ID: id, Attempt: true, Keys: mediaKeys(object, thumbnail)}, err
	})
	return append(result, attempts...), dbError(err)
}

func mediaKeys(keys ...string) []string {
	var result []string
	for _, key := range keys {
		if strings.HasPrefix(key, media.AvatarPrefix+"temp/") || strings.HasPrefix(key, media.CandidatePrefix) ||
			strings.HasPrefix(key, media.MessagePrefix+"temp/") || strings.HasPrefix(key, media.MessageCandidatePrefix) {
			result = append(result, key)
		}
	}
	return result
}

func (s *Store) Removed(ctx context.Context, item media.Removal, _ time.Time) error {
	query := `DELETE FROM attachments WHERE id = $1 AND status = 'DELETING'`
	if item.TempOnly {
		query = `UPDATE attachments SET temp_object_key = NULL WHERE id = $1 AND status = 'READY'`
	} else if item.Attempt {
		query = `DELETE FROM avatar_validation_attempts WHERE id = $1`
	}
	_, err := s.pool.Exec(ctx, query, item.ID)
	return dbError(err)
}

func (s *Store) KeepCandidate(ctx context.Context, key string) (bool, error) {
	var keep bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM attachments WHERE object_key = $1 OR thumbnail_key = $1
		UNION ALL
		SELECT 1 FROM avatar_validation_attempts v JOIN attachments a ON a.avatar_lease_id = v.id
		WHERE v.object_key = $1 OR v.thumbnail_key = $1)`, key).Scan(&keep)
	return keep, dbError(err)
}
