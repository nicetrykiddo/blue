package database

import "time"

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

func (db *DB) GetDiscordCTFEvent(id int) (*CTFEvent, error) {
	row := db.conn.QueryRow(`
		SELECT
			e.id, e.ctftime_id, e.source, e.title, e.description, e.url, e.ctftime_url,
			e.format, e.prizes, e.restrictions, e.location, e.logo, e.onsite,
			e.ctftime_participants, e.start_time, e.finish_time, 0 AS forum_topic_id,
			0 AS initial_message_id, COUNT(p.user_id) AS vote_count
		FROM ctf_events e
		LEFT JOIN discord_ctf_participants p ON p.ctf_event_id = e.id
		WHERE e.id = $1
		GROUP BY e.id
	`, id)

	event, err := scanCTFEvent(row)
	if err != nil {
		return nil, err
	}

	return event, nil
}

func (db *DB) ListDiscordLiveCTFEvents(now time.Time, limit int) ([]CTFEvent, error) {
	rows, err := db.conn.Query(`
		SELECT
			e.id, e.ctftime_id, e.source, e.title, e.description, e.url, e.ctftime_url,
			e.format, e.prizes, e.restrictions, e.location, e.logo, e.onsite,
			e.ctftime_participants, e.start_time, e.finish_time, 0 AS forum_topic_id,
			0 AS initial_message_id, COUNT(p.user_id) AS vote_count
		FROM ctf_events e
		LEFT JOIN discord_ctf_participants p ON p.ctf_event_id = e.id
		WHERE e.start_time <= $1 AND e.finish_time > $1 AND e.onsite = FALSE
		GROUP BY e.id
		ORDER BY e.finish_time ASC
		LIMIT $2
	`, now, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	return scanCTFEvents(rows)
}

func (db *DB) ListDiscordUpcomingCTFEvents(now, until time.Time, limit int) ([]CTFEvent, error) {
	rows, err := db.conn.Query(`
		SELECT
			e.id, e.ctftime_id, e.source, e.title, e.description, e.url, e.ctftime_url,
			e.format, e.prizes, e.restrictions, e.location, e.logo, e.onsite,
			e.ctftime_participants, e.start_time, e.finish_time, 0 AS forum_topic_id,
			0 AS initial_message_id, COUNT(p.user_id) AS vote_count
		FROM ctf_events e
		LEFT JOIN discord_ctf_participants p ON p.ctf_event_id = e.id
		WHERE e.finish_time > $1 AND e.start_time <= $2 AND e.onsite = FALSE
		GROUP BY e.id
		ORDER BY e.start_time ASC
		LIMIT $3
	`, now, until, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	return scanCTFEvents(rows)
}

func (db *DB) AddDiscordCTFParticipant(eventID int, userID int64, username, firstName, lastName string) (bool, int, error) {
	result, err := db.conn.Exec(`
		INSERT INTO discord_ctf_participants (ctf_event_id, user_id, username, first_name, last_name)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (ctf_event_id, user_id) DO NOTHING
	`, eventID, userID, username, firstName, lastName)
	if err != nil {
		return false, 0, err
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return false, 0, err
	}

	count, err := db.GetDiscordCTFParticipantCount(eventID)
	if err != nil {
		return rowsAffected > 0, 0, err
	}

	return rowsAffected > 0, count, nil
}

func (db *DB) RemoveDiscordCTFParticipant(eventID int, userID int64) (bool, int, error) {
	result, err := db.conn.Exec(`
		DELETE FROM discord_ctf_participants
		WHERE ctf_event_id = $1 AND user_id = $2
	`, eventID, userID)
	if err != nil {
		return false, 0, err
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return false, 0, err
	}

	count, err := db.GetDiscordCTFParticipantCount(eventID)
	if err != nil {
		return rowsAffected > 0, 0, err
	}

	return rowsAffected > 0, count, nil
}

func (db *DB) GetDiscordCTFParticipantCount(eventID int) (int, error) {
	var count int
	err := db.conn.QueryRow("SELECT COUNT(*) FROM discord_ctf_participants WHERE ctf_event_id = $1", eventID).Scan(&count)
	return count, err
}

func (db *DB) ListDiscordCTFParticipants(eventID int) ([]CTFParticipant, error) {
	rows, err := db.conn.Query(`
		SELECT user_id, username, first_name, last_name
		FROM discord_ctf_participants
		WHERE ctf_event_id = $1
		ORDER BY joined_at ASC
	`, eventID)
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
			&participant.LastName,
		); err != nil {
			return nil, err
		}
		participants = append(participants, participant)
	}

	return participants, rows.Err()
}
