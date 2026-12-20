package database

import (
	"context"
	"database/sql"
	"time"
)

type CalendarChoice struct {
	ID      int
	Title   string
	Start   time.Time
	Live    bool
	Players int
}

// CalendarChoices is shared by slash command autocomplete and the VPS picker.
func (db *DB) CalendarChoices(ctx context.Context, guild string) ([]CalendarChoice, error) {
	rows, err := db.conn.QueryContext(ctx, `
 SELECT e.id,e.title,e.start_time,e.start_time<=now(),count(p.user_id)
 FROM ctf_events e LEFT JOIN discord_ctf_participants p ON e.id=p.ctf_event_id
 WHERE e.finish_time>now() AND NOT e.onsite
 AND NOT EXISTS (SELECT 1 FROM discord_ctf_cancellations c WHERE c.guild_id=$1 AND c.ctf_event_id=e.id)
 GROUP BY e.id ORDER BY (count(p.user_id)>0) DESC,e.start_time,e.id`, guild)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []CalendarChoice{}
	for rows.Next() {
		var e CalendarChoice
		if err := rows.Scan(&e.ID, &e.Title, &e.Start, &e.Live, &e.Players); err != nil {
			return nil, err
		}
		result = append(result, e)
	}
	return result, rows.Err()
}

// The picker must not run migrations or start a second bot.
func ReadCalendar(ctx context.Context, dsn, guild string) ([]CalendarChoice, error) {
	conn, err := sql.Open("postgres", dsn)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	return (&DB{conn: conn}).CalendarChoices(ctx, guild)
}

type PersonalEvent struct {
	ID         int
	Title      string
	Start, End time.Time
	Registered bool
}

func (db *DB) PersonalEvents(ctx context.Context, guild string, uid int64) ([]PersonalEvent, error) {
	rows, err := db.conn.QueryContext(ctx, `
 SELECT e.id,e.title,e.start_time,e.finish_time,p.registered
 FROM discord_ctf_participants p JOIN ctf_events e ON e.id=p.ctf_event_id
 WHERE p.user_id=$1 AND e.finish_time>now()
 AND NOT EXISTS(SELECT 1 FROM discord_ctf_cancellations c WHERE c.guild_id=$2 AND c.ctf_event_id=e.id)
 ORDER BY e.start_time,e.id`, uid, guild)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var events []PersonalEvent
	for rows.Next() {
		var e PersonalEvent
		if err := rows.Scan(&e.ID, &e.Title, &e.Start, &e.End, &e.Registered); err != nil {
			return nil, err
		}
		events = append(events, e)
	}
	return events, rows.Err()
}

func (e *DiscordEvent) SetRegistered(uid int64, value bool) (bool, error) {
	result, err := e.tx.ExecContext(e.ctx, `
 UPDATE discord_ctf_participants p SET registered=$3 FROM ctf_events c
 WHERE p.ctf_event_id=$1 AND p.user_id=$2 AND c.id=p.ctf_event_id AND c.finish_time>now()`, e.eventID, uid, value)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}
