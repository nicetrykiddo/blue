package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ReserveDiscordDelivery keeps Discord delivery state independent of Telegram.
func (db *DB) ReserveDiscordDelivery(key string) (bool, error) {
	result, err := db.conn.Exec("INSERT INTO discord_deliveries (delivery_key) VALUES ($1) ON CONFLICT DO NOTHING", key)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

func (db *DB) ClearDiscordDelivery(key string) error {
	_, err := db.conn.Exec("DELETE FROM discord_deliveries WHERE delivery_key = $1", key)
	return err
}

const discordEventQuery = `
		SELECT
			e.id, e.ctftime_id, e.source, e.title, e.description, e.url, e.ctftime_url,
			e.format, e.prizes, e.restrictions, e.location, e.logo, e.onsite,
			e.ctftime_participants, e.start_time, e.finish_time, 0 AS forum_topic_id,
			0 AS initial_message_id, COUNT(p.user_id) AS vote_count
		FROM ctf_events e
		LEFT JOIN discord_ctf_participants p ON p.ctf_event_id = e.id
		WHERE e.id = $1
		GROUP BY e.id
	`

func (db *DB) GetDiscordCTFEvent(id int) (*CTFEvent, error) {
	return scanCTFEvent(db.conn.QueryRow(discordEventQuery, id))
}

func (db *DB) SaveDiscordManualCTF(ctx context.Context, guildID string, event *CTFEvent) (int, error) {
	var id int
	err := db.WithDiscordEvent(ctx, guildID, 0, func(e *DiscordEvent) error {
		err := e.tx.QueryRowContext(ctx, `
			SELECT id FROM ctf_events
			WHERE source = 'manual' AND LOWER(title) = LOWER($1) AND start_time = $2
			ORDER BY id LIMIT 1
		`, event.Title, event.StartTime).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			id, err = insertManualCTF(e.tx, event)
		}
		return err
	})
	return id, err
}
func (db *DB) ListDiscordLiveCTFEvents(now time.Time, limit int, guildID string) ([]CTFEvent, error) {
	rows, err := db.conn.Query(`
		SELECT
			e.id, e.ctftime_id, e.source, e.title, e.description, e.url, e.ctftime_url,
			e.format, e.prizes, e.restrictions, e.location, e.logo, e.onsite,
			e.ctftime_participants, e.start_time, e.finish_time, 0 AS forum_topic_id,
			0 AS initial_message_id, COUNT(p.user_id) AS vote_count
		FROM ctf_events e
		LEFT JOIN discord_ctf_participants p ON p.ctf_event_id = e.id
		WHERE e.start_time <= $1 AND e.finish_time > $1 AND e.onsite = FALSE
		AND NOT EXISTS (SELECT 1 FROM discord_ctf_cancellations c WHERE c.guild_id = $3 AND c.ctf_event_id = e.id)
		GROUP BY e.id
		ORDER BY e.finish_time ASC, e.id ASC
		LIMIT NULLIF($2, 0)
	`, now, limit, guildID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	return scanCTFEvents(rows)
}

func (db *DB) ListDiscordUpcomingCTFEvents(now, until time.Time, limit int, guildID string) ([]CTFEvent, error) {
	rows, err := db.conn.Query(`
		SELECT
			e.id, e.ctftime_id, e.source, e.title, e.description, e.url, e.ctftime_url,
			e.format, e.prizes, e.restrictions, e.location, e.logo, e.onsite,
			e.ctftime_participants, e.start_time, e.finish_time, 0 AS forum_topic_id,
			0 AS initial_message_id, COUNT(p.user_id) AS vote_count
		FROM ctf_events e
		LEFT JOIN discord_ctf_participants p ON p.ctf_event_id = e.id
		WHERE e.finish_time > $1 AND e.start_time <= $2 AND e.onsite = FALSE
		AND NOT EXISTS (SELECT 1 FROM discord_ctf_cancellations c WHERE c.guild_id = $4 AND c.ctf_event_id = e.id)
		GROUP BY e.id
		ORDER BY e.start_time ASC, e.id ASC
		LIMIT NULLIF($3, 0)
	`, now, until, limit, guildID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	return scanCTFEvents(rows)
}

// DiscordEvent serializes role and roster changes for one event across Blue processes.
type DiscordEvent struct {
	tx      *sql.Tx
	ctx     context.Context
	guildID string
	eventID int
}

func (db *DB) WithDiscordEvent(ctx context.Context, guildID string, eventID int, update func(*DiscordEvent) error) error {
	tx, err := db.conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtext($1), $2)", guildID, eventID); err != nil {
		return err
	}
	if err = update(&DiscordEvent{tx: tx, ctx: ctx, guildID: guildID, eventID: eventID}); err != nil {
		return err
	}
	return tx.Commit()
}

func discordRoleID(row *sql.Row) (string, error) {
	var roleID string
	err := row.Scan(&roleID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return roleID, err
}

const discordRoleQuery = "SELECT role_id FROM discord_ctf_roles WHERE guild_id = $1 AND ctf_event_id = $2"

func (db *DB) GetDiscordEventRole(ctx context.Context, guildID string, eventID int) (string, error) {
	return discordRoleID(db.conn.QueryRowContext(ctx, discordRoleQuery, guildID, eventID))
}

func (e *DiscordEvent) Role() (string, error) {
	return discordRoleID(e.tx.QueryRowContext(e.ctx, discordRoleQuery, e.guildID, e.eventID))
}

func (e *DiscordEvent) SaveRole(roleID string) error {
	_, err := e.tx.ExecContext(e.ctx, `
		INSERT INTO discord_ctf_roles (guild_id, ctf_event_id, role_id)
		VALUES ($1, $2, $3)
		ON CONFLICT (guild_id, ctf_event_id) DO UPDATE SET role_id = EXCLUDED.role_id
	`, e.guildID, e.eventID, roleID)
	return err
}

func (e *DiscordEvent) ClearRole() error {
	_, err := e.tx.ExecContext(e.ctx, "DELETE FROM discord_ctf_roles WHERE guild_id = $1 AND ctf_event_id = $2", e.guildID, e.eventID)
	return err
}

func (db *DB) ListExpiredDiscordEventRoles(ctx context.Context, guildID string, now time.Time) ([]int, error) {
	rows, err := db.conn.QueryContext(ctx, `
		SELECT r.ctf_event_id
		FROM discord_ctf_roles r
		LEFT JOIN ctf_events e ON e.id = r.ctf_event_id
		WHERE r.guild_id = $1 AND (e.id IS NULL OR e.finish_time <= $2)
		ORDER BY r.ctf_event_id
	`, guildID, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (e *DiscordEvent) Expired(now time.Time) (bool, error) {
	var end time.Time
	err := e.tx.QueryRowContext(e.ctx, "SELECT finish_time FROM ctf_events WHERE id = $1 FOR SHARE", e.eventID).Scan(&end)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	return !end.After(now), err
}

type DiscordCTFPost struct {
	ThreadID  string
	MessageID string
}

const discordPostQuery = "SELECT thread_id, message_id FROM discord_ctf_posts WHERE guild_id = $1 AND ctf_event_id = $2"

func scanDiscordPost(row *sql.Row) (DiscordCTFPost, error) {
	var post DiscordCTFPost
	err := row.Scan(&post.ThreadID, &post.MessageID)
	if errors.Is(err, sql.ErrNoRows) {
		return DiscordCTFPost{}, nil
	}
	return post, err
}

func (db *DB) GetDiscordCTFPost(ctx context.Context, guildID string, eventID int) (DiscordCTFPost, error) {
	return scanDiscordPost(db.conn.QueryRowContext(ctx, discordPostQuery, guildID, eventID))
}

func (e *DiscordEvent) Post() (DiscordCTFPost, error) {
	return scanDiscordPost(e.tx.QueryRowContext(e.ctx, discordPostQuery, e.guildID, e.eventID))
}

func (e *DiscordEvent) SavePost(post DiscordCTFPost) error {
	_, err := e.tx.ExecContext(e.ctx, `
		INSERT INTO discord_ctf_posts (guild_id, ctf_event_id, thread_id, message_id)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (guild_id, ctf_event_id)
		DO UPDATE SET thread_id = EXCLUDED.thread_id, message_id = EXCLUDED.message_id, prune_after = EXCLUDED.prune_after
	`, e.guildID, e.eventID, post.ThreadID, post.MessageID)
	return err
}

func (e *DiscordEvent) ClearPost() error {
	_, err := e.tx.ExecContext(e.ctx, "DELETE FROM discord_ctf_posts WHERE guild_id = $1 AND ctf_event_id = $2", e.guildID, e.eventID)
	return err
}

func (e *DiscordEvent) MarkPostEmpty() error {
	_, err := e.tx.ExecContext(e.ctx,
		"UPDATE discord_ctf_posts SET prune_after = NOW() WHERE guild_id = $1 AND ctf_event_id = $2", e.guildID, e.eventID)
	return err
}

const discordPrunable = `
	(p.prune_after <= $2 OR e.finish_time <= $2)
	AND NOT EXISTS (
		SELECT 1 FROM discord_ctf_participants r WHERE r.ctf_event_id = p.ctf_event_id
	)
`

func (db *DB) ListPrunableDiscordCTFPosts(ctx context.Context, guildID string, now time.Time) ([]int, error) {
	rows, err := db.conn.QueryContext(ctx, `
		SELECT p.ctf_event_id FROM discord_ctf_posts p JOIN ctf_events e ON e.id = p.ctf_event_id
		WHERE p.guild_id = $1 AND `+discordPrunable+`
		ORDER BY p.prune_after
	`, guildID, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (e *DiscordEvent) Prunable(now time.Time) (bool, error) {
	var prunable bool
	err := e.tx.QueryRowContext(e.ctx, `
		SELECT EXISTS (
			SELECT 1 FROM discord_ctf_posts p JOIN ctf_events e ON e.id = p.ctf_event_id
			WHERE p.guild_id = $1 AND p.ctf_event_id = $3 AND `+discordPrunable+`
		)
	`, e.guildID, now, e.eventID).Scan(&prunable)
	return prunable, err
}

func (e *DiscordEvent) Details() (*CTFEvent, error) {
	return scanCTFEvent(e.tx.QueryRowContext(e.ctx, discordEventQuery, e.eventID))
}

const discordCancelledQuery = "SELECT EXISTS (SELECT 1 FROM discord_ctf_cancellations WHERE guild_id = $1 AND ctf_event_id = $2)"

func (db *DB) IsDiscordCTFCancelled(ctx context.Context, guildID string, id int) (bool, error) {
	var cancelled bool
	err := db.conn.QueryRowContext(ctx, discordCancelledQuery, guildID, id).Scan(&cancelled)
	return cancelled, err
}

func (e *DiscordEvent) Cancelled() (bool, error) {
	var cancelled bool
	err := e.tx.QueryRowContext(e.ctx, discordCancelledQuery, e.guildID, e.eventID).Scan(&cancelled)
	return cancelled, err
}

func (e *DiscordEvent) CancelSignup() error {
	if _, err := e.tx.ExecContext(e.ctx, `
		INSERT INTO discord_ctf_cancellations (guild_id, ctf_event_id)
		VALUES ($1, $2) ON CONFLICT DO NOTHING
	`, e.guildID, e.eventID); err != nil {
		return err
	}
	_, err := e.tx.ExecContext(e.ctx, "DELETE FROM discord_ctf_participants WHERE ctf_event_id = $1", e.eventID)
	return err
}

func (e *DiscordEvent) FinishSignupReset(channelID string) error {
	prefix := fmt.Sprintf("start:%s:%d:", channelID, e.eventID)
	if _, err := e.tx.ExecContext(e.ctx, "DELETE FROM discord_deliveries WHERE starts_with(delivery_key, $1)", prefix); err != nil {
		return err
	}
	_, err := e.tx.ExecContext(e.ctx, "DELETE FROM discord_ctf_cancellations WHERE guild_id = $1 AND ctf_event_id = $2", e.guildID, e.eventID)
	return err
}

func (e *DiscordEvent) ReserveReminder(channelID string, start time.Time) (bool, error) {
	key := fmt.Sprintf("start:%s:%d:%d", channelID, e.eventID, start.Unix())
	result, err := e.tx.ExecContext(e.ctx, "INSERT INTO discord_deliveries (delivery_key) VALUES ($1) ON CONFLICT DO NOTHING", key)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

func (e *DiscordEvent) HasParticipant(userID int64) (bool, error) {
	var found bool
	err := e.tx.QueryRowContext(e.ctx, `
		SELECT EXISTS (SELECT 1 FROM discord_ctf_participants WHERE ctf_event_id = $1 AND user_id = $2)
	`, e.eventID, userID).Scan(&found)
	return found, err
}

func (db *DB) ListDiscordCTFCleanup(ctx context.Context, guildID string) ([]int, error) {
	rows, err := db.conn.QueryContext(ctx, `
		SELECT ctf_event_id FROM discord_ctf_cancellations WHERE guild_id = $1
	`, guildID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (e *DiscordEvent) SetParticipant(p CTFParticipant, join bool) (bool, int, error) {
	var result sql.Result
	var err error
	if join {
		result, err = e.tx.ExecContext(e.ctx, `
			INSERT INTO discord_ctf_participants (ctf_event_id, user_id, username, first_name, last_name)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (ctf_event_id, user_id) DO NOTHING
		`, e.eventID, p.UserID, p.Username, p.FirstName, p.LastName)
	} else {
		result, err = e.tx.ExecContext(e.ctx,
			"DELETE FROM discord_ctf_participants WHERE ctf_event_id = $1 AND user_id = $2", e.eventID, p.UserID)
	}
	if err != nil {
		return false, 0, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return false, 0, err
	}
	var count int
	err = e.tx.QueryRowContext(e.ctx, "SELECT COUNT(*) FROM discord_ctf_participants WHERE ctf_event_id = $1", e.eventID).Scan(&count)
	return n > 0, count, err
}

const discordParticipantsQuery = `
	SELECT user_id, username, first_name, last_name, registered
	FROM discord_ctf_participants
	WHERE ctf_event_id = $1
	ORDER BY joined_at ASC
`

func (db *DB) ListDiscordCTFParticipants(eventID int) ([]CTFParticipant, error) {
	return scanDiscordParticipants(db.conn.Query(discordParticipantsQuery, eventID))
}

func (e *DiscordEvent) Participants() ([]CTFParticipant, error) {
	return scanDiscordParticipants(e.tx.QueryContext(e.ctx, discordParticipantsQuery, e.eventID))
}

func scanDiscordParticipants(rows *sql.Rows, err error) ([]CTFParticipant, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var participants []CTFParticipant
	for rows.Next() {
		var participant CTFParticipant
		if err := rows.Scan(
			&participant.UserID,
			&participant.Username,
			&participant.FirstName,
			&participant.LastName, &participant.Registered,
		); err != nil {
			return nil, err
		}
		participants = append(participants, participant)
	}

	return participants, rows.Err()
}

// UpdateDiscordCTFHub serializes the creation of the one button board for a guild.
func (db *DB) UpdateDiscordCTFHub(ctx context.Context, guildID, channelID string, update func(string) (string, error)) error {
	// Event ID zero is reserved for board updates; it is never a real catalogue ID.
	return db.WithDiscordEvent(ctx, guildID, 0, func(e *DiscordEvent) error {
		row := e.tx.QueryRowContext(ctx, "SELECT message_id FROM discord_ctf_hubs WHERE guild_id = $1 AND channel_id = $2", guildID, channelID)
		previous, err := discordRoleID(row)
		if err != nil {
			return err
		}
		current, err := update(previous)
		if err != nil || current == previous {
			return err
		}
		_, err = e.tx.ExecContext(ctx, `
			INSERT INTO discord_ctf_hubs (guild_id, channel_id, message_id) VALUES ($1, $2, $3)
			ON CONFLICT (guild_id, channel_id) DO UPDATE SET message_id = EXCLUDED.message_id
		`, guildID, channelID, current)
		return err
	})
}
