package util

import (
	"database/sql"
	"fmt"
	"time"
)

func InitDB(db *sql.DB) error {
	createGamesTableQuery := `
		CREATE TABLE IF NOT EXISTS games (
			id INTEGER GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
			name TEXT
		);
	`
	createPointsTableQuery := `
		CREATE TABLE IF NOT EXISTS points (
			id INTEGER GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
			discordid TEXT,
			points INTEGER
		);
	`

	createNameHistoryTableQuery := `
		CREATE TABLE IF NOT EXISTS names (
			id INTEGER GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
			guild_id TEXT NOT NULL,
			user_id TEXT NOT NULL,
			new_display_name TEXT NOT NULL,
			changed_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
		);`

	createCivTurnsTableQuery := `
		CREATE TABLE IF NOT EXISTS civ_turns (
			id INTEGER GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
			game_name TEXT,
			turn_number INTEGER,
			player_name TEXT,
			received_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
		);`

	_, err := db.Exec(createGamesTableQuery)
	if err != nil {
		return fmt.Errorf("failed to create games table. %w", err)
	}

	_, err = db.Exec(createPointsTableQuery)
	if err != nil {
		return fmt.Errorf("failed to create points table. %w", err)
	}

	_, err = db.Exec(createNameHistoryTableQuery)
	if err != nil {
		return fmt.Errorf("Failed to create name history table. %w", err)
	}

	_, err = db.Exec(createCivTurnsTableQuery)
	if err != nil {
		return fmt.Errorf("failed to create civ_turns table. %w", err)
	}

	// Enforce dedup: a given (game, turn, player) notification is unique, so
	// duplicate webhook deliveries collide instead of inserting a second row.
	createCivTurnsDedupIndexQuery := `
		CREATE UNIQUE INDEX IF NOT EXISTS civ_turns_dedup
			ON civ_turns (game_name, turn_number, player_name);`
	_, err = db.Exec(createCivTurnsDedupIndexQuery)
	if err != nil {
		return fmt.Errorf("failed to create civ_turns dedup index. %w", err)
	}

	return nil

}

type NameDBEntry struct {
	GuildID        string
	UserID         string
	NewDisplayName string
}

func AddNameEntry(db *sql.DB, entry NameDBEntry) error {
	addNameEntryQuery := `INSERT INTO names (guild_id, user_id, new_display_name) VALUES ($1, $2, $3)`
	_, err := db.Exec(addNameEntryQuery, entry.GuildID, entry.UserID, entry.NewDisplayName)
	if err != nil {
		return fmt.Errorf("Failed to write name change update to the DB. %w", err)
	}
	return nil
}

type CivTurnEntry struct {
	GameName   string
	PlayerName string
	TurnNumber int
}

// AddCivTurn records a turn notification, deduplicating on
// (game_name, turn_number, player_name). It returns true if a new row was
// inserted, or false if this notification was already recorded (a duplicate
// delivery). The uniqueness is enforced atomically by the DB, so concurrent
// duplicate requests can't both insert.
func AddCivTurn(db *sql.DB, entry CivTurnEntry) (bool, error) {
	addCivTurnQuery := `
		INSERT INTO civ_turns (game_name, turn_number, player_name)
		VALUES ($1, $2, $3)
		ON CONFLICT (game_name, turn_number, player_name) DO NOTHING`
	res, err := db.Exec(addCivTurnQuery, entry.GameName, entry.TurnNumber, entry.PlayerName)
	if err != nil {
		return false, fmt.Errorf("failed to write civ turn to the DB. %w", err)
	}
	inserted, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("failed to read civ turn insert result. %w", err)
	}
	return inserted > 0, nil
}

// CivTurn is one recorded turn notification: the moment it became
// PlayerName's turn in TurnNumber of GameName.
type CivTurn struct {
	GameName   string
	PlayerName string
	TurnNumber int
	ReceivedAt time.Time
}

// GetCivTurns returns every recorded turn notification for a game, in the order
// the turns were taken (turn number, then arrival time). The game name is
// matched case-insensitively so it can be typed by hand. Rows with missing
// fields are filtered out rather than failing the whole query.
func GetCivTurns(db *sql.DB, gameName string) ([]CivTurn, error) {
	query := `
		SELECT game_name, turn_number, player_name, received_at
		FROM civ_turns
		WHERE LOWER(game_name) = LOWER($1)
			AND game_name IS NOT NULL
			AND turn_number IS NOT NULL
			AND player_name IS NOT NULL
		ORDER BY turn_number ASC, received_at ASC`
	rows, err := db.Query(query, gameName)
	if err != nil {
		return nil, fmt.Errorf("failed to query civ turns. %w", err)
	}
	defer rows.Close()

	var turns []CivTurn
	for rows.Next() {
		var turn CivTurn
		if err := rows.Scan(&turn.GameName, &turn.TurnNumber, &turn.PlayerName, &turn.ReceivedAt); err != nil {
			return nil, fmt.Errorf("failed to scan civ turn row. %w", err)
		}
		turns = append(turns, turn)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read civ turn rows. %w", err)
	}

	return turns, nil
}

// GetCurrentCivTurns returns the most recent turn notification for each game —
// whoever was last told it's their turn is whoever we still owe a turn. Pass a
// game name to narrow it to one game, or "" for every game with recorded turns.
// Results are ordered most recently active game first.
func GetCurrentCivTurns(db *sql.DB, gameName string) ([]CivTurn, error) {
	query := `
		SELECT game_name, turn_number, player_name, received_at
		FROM (
			SELECT DISTINCT ON (game_name) game_name, turn_number, player_name, received_at
			FROM civ_turns
			WHERE game_name IS NOT NULL
				AND turn_number IS NOT NULL
				AND player_name IS NOT NULL
				AND ($1::text = '' OR LOWER(game_name) = LOWER($1::text))
			ORDER BY game_name, turn_number DESC, received_at DESC
		) latest
		ORDER BY received_at DESC`
	rows, err := db.Query(query, gameName)
	if err != nil {
		return nil, fmt.Errorf("failed to query current civ turns. %w", err)
	}
	defer rows.Close()

	var turns []CivTurn
	for rows.Next() {
		var turn CivTurn
		if err := rows.Scan(&turn.GameName, &turn.TurnNumber, &turn.PlayerName, &turn.ReceivedAt); err != nil {
			return nil, fmt.Errorf("failed to scan current civ turn row. %w", err)
		}
		turns = append(turns, turn)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read current civ turn rows. %w", err)
	}

	return turns, nil
}

// ListCivGames returns the names of every game with recorded turns, busiest
// first, so a bad game name can be answered with the real options.
func ListCivGames(db *sql.DB) ([]string, error) {
	query := `
		SELECT game_name
		FROM civ_turns
		WHERE game_name IS NOT NULL
		GROUP BY game_name
		ORDER BY COUNT(*) DESC, game_name ASC`
	rows, err := db.Query(query)
	if err != nil {
		return nil, fmt.Errorf("failed to query civ games. %w", err)
	}
	defer rows.Close()

	var games []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("failed to scan civ game row. %w", err)
		}
		games = append(games, name)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read civ game rows. %w", err)
	}

	return games, nil
}

type NameHistoryEntry struct {
	ID             int
	GuildID        string
	UserID         string
	NewDisplayName string
	ChangedAt      string
}

func GetNameHistory(db *sql.DB, guildID string, userID string) ([]NameHistoryEntry, error) {
	query := `SELECT id, guild_id, user_id, new_display_name, TO_CHAR(changed_at, 'Mon DD, YYYY HH24:MI') FROM names WHERE guild_id = $1 AND user_id = $2 ORDER BY changed_at DESC`
	rows, err := db.Query(query, guildID, userID)
	if err != nil {
		return nil, fmt.Errorf("Failed to query name history. %w", err)
	}
	defer rows.Close()

	var history []NameHistoryEntry
	for rows.Next() {
		var entry NameHistoryEntry
		err := rows.Scan(&entry.ID, &entry.GuildID, &entry.UserID, &entry.NewDisplayName, &entry.ChangedAt)
		if err != nil {
			return nil, fmt.Errorf("Failed to scan name history row. %w", err)
		}
		history = append(history, entry)
	}

	return history, nil
}
