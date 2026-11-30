package database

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
