package util

import (
	"database/sql"
	"fmt"
	"strings"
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

	// The Steam tables below use natural primary keys rather than the identity
	// columns the older tables use: they're all keyed caches written with
	// ON CONFLICT ... DO UPDATE, which needs a real constraint to conflict on.
	createSteamAccountsTableQuery := `
		CREATE TABLE IF NOT EXISTS steam_accounts (
			discord_id   TEXT PRIMARY KEY,
			steam_id     TEXT NOT NULL,
			persona_name TEXT,
			linked_at    TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
		);`

	// steam_libraries tracks when each library was last pulled. It's separate
	// from steam_owned_games because a private or genuinely empty library
	// produces zero game rows, leaving nowhere to record that we did check — so
	// without this table those accounts would be refetched on every comparison.
	createSteamLibrariesTableQuery := `
		CREATE TABLE IF NOT EXISTS steam_libraries (
			steam_id     TEXT PRIMARY KEY,
			game_count   INTEGER NOT NULL DEFAULT 0,
			refreshed_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
		);`

	createSteamOwnedGamesTableQuery := `
		CREATE TABLE IF NOT EXISTS steam_owned_games (
			steam_id         TEXT    NOT NULL,
			appid            BIGINT  NOT NULL,
			name             TEXT,
			playtime_forever INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (steam_id, appid)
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

	_, err = db.Exec(createSteamAccountsTableQuery)
	if err != nil {
		return fmt.Errorf("failed to create steam_accounts table. %w", err)
	}

	_, err = db.Exec(createSteamLibrariesTableQuery)
	if err != nil {
		return fmt.Errorf("failed to create steam_libraries table. %w", err)
	}

	_, err = db.Exec(createSteamOwnedGamesTableQuery)
	if err != nil {
		return fmt.Errorf("failed to create steam_owned_games table. %w", err)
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

// SteamAccount links a Discord user to the Steam account they registered.
type SteamAccount struct {
	DiscordID   string
	SteamID     string
	PersonaName string
	LinkedAt    time.Time
}

// UpsertSteamAccount links a Steam account to a Discord user, replacing any
// existing link for that user so re-registering just moves the link.
func UpsertSteamAccount(db *sql.DB, account SteamAccount) error {
	query := `
		INSERT INTO steam_accounts (discord_id, steam_id, persona_name, linked_at)
		VALUES ($1, $2, $3, CURRENT_TIMESTAMP)
		ON CONFLICT (discord_id) DO UPDATE
			SET steam_id = EXCLUDED.steam_id,
				persona_name = EXCLUDED.persona_name,
				linked_at = EXCLUDED.linked_at`
	_, err := db.Exec(query, account.DiscordID, account.SteamID, account.PersonaName)
	if err != nil {
		return fmt.Errorf("failed to write steam account link to the DB. %w", err)
	}
	return nil
}

// GetSteamAccount returns the Steam account linked to a Discord user, or
// (nil, nil) when that user hasn't registered one.
func GetSteamAccount(db *sql.DB, discordID string) (*SteamAccount, error) {
	query := `
		SELECT discord_id, steam_id, COALESCE(persona_name, ''), linked_at
		FROM steam_accounts
		WHERE discord_id = $1`
	var account SteamAccount
	err := db.QueryRow(query, discordID).Scan(&account.DiscordID, &account.SteamID, &account.PersonaName, &account.LinkedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to query steam account. %w", err)
	}
	return &account, nil
}

// GetSteamAccounts returns the links for whichever of the given Discord users
// have registered one. Users without a link are simply absent from the result,
// so the caller compares lengths to find them. The IDs are passed as one
// comma-joined string because this driver won't encode a Go slice as an array
// parameter; string_to_array unpacks it server-side.
func GetSteamAccounts(db *sql.DB, discordIDs []string) ([]SteamAccount, error) {
	if len(discordIDs) == 0 {
		return nil, nil
	}
	query := `
		SELECT discord_id, steam_id, COALESCE(persona_name, ''), linked_at
		FROM steam_accounts
		WHERE discord_id = ANY(string_to_array($1, ','))`
	rows, err := db.Query(query, strings.Join(discordIDs, ","))
	if err != nil {
		return nil, fmt.Errorf("failed to query steam accounts. %w", err)
	}
	defer rows.Close()

	var accounts []SteamAccount
	for rows.Next() {
		var account SteamAccount
		if err := rows.Scan(&account.DiscordID, &account.SteamID, &account.PersonaName, &account.LinkedAt); err != nil {
			return nil, fmt.Errorf("failed to scan steam account row. %w", err)
		}
		accounts = append(accounts, account)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read steam account rows. %w", err)
	}

	return accounts, nil
}

// DeleteSteamAccount removes a user's Steam link, reporting whether there was
// one to remove so the caller can tell "unlinked" from "wasn't linked".
func DeleteSteamAccount(db *sql.DB, discordID string) (bool, error) {
	res, err := db.Exec(`DELETE FROM steam_accounts WHERE discord_id = $1`, discordID)
	if err != nil {
		return false, fmt.Errorf("failed to delete steam account link. %w", err)
	}
	deleted, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("failed to read steam account delete result. %w", err)
	}
	return deleted > 0, nil
}

// OwnedGame is one game in a Steam library. PlaytimeForever is in minutes,
// which is how Steam reports it.
type OwnedGame struct {
	AppID           int64
	Name            string
	PlaytimeForever int
}

// steamLibraryInsertChunk bounds how many games go into one INSERT. Each row
// costs three parameters and Postgres caps a statement at 65535.
const steamLibraryInsertChunk = 2000

// ReplaceSteamLibrary overwrites the cached library for a Steam account and
// stamps it as freshly fetched. The delete and the inserts run in one
// transaction so a failure part way through can't leave a partial library
// looking authoritative; the freshness stamp is written last, so even if the
// transaction were dropped the worst case is a cache that looks stale.
func ReplaceSteamLibrary(db *sql.DB, steamID string, games []OwnedGame) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("failed to begin steam library transaction. %w", err)
	}
	// No-op once Commit has succeeded.
	defer tx.Rollback()

	if _, err := tx.Exec(`DELETE FROM steam_owned_games WHERE steam_id = $1`, steamID); err != nil {
		return fmt.Errorf("failed to clear cached steam library. %w", err)
	}

	for start := 0; start < len(games); start += steamLibraryInsertChunk {
		end := start + steamLibraryInsertChunk
		if end > len(games) {
			end = len(games)
		}
		chunk := games[start:end]

		var query strings.Builder
		query.WriteString(`INSERT INTO steam_owned_games (steam_id, appid, name, playtime_forever) VALUES `)
		args := make([]any, 0, len(chunk)*4)
		for n, game := range chunk {
			if n > 0 {
				query.WriteString(", ")
			}
			fmt.Fprintf(&query, "($%d, $%d, $%d, $%d)", len(args)+1, len(args)+2, len(args)+3, len(args)+4)
			args = append(args, steamID, game.AppID, game.Name, game.PlaytimeForever)
		}
		// A library can legitimately list the same appid twice; keep the first.
		query.WriteString(" ON CONFLICT (steam_id, appid) DO NOTHING")

		if _, err := tx.Exec(query.String(), args...); err != nil {
			return fmt.Errorf("failed to write cached steam library. %w", err)
		}
	}

	stampQuery := `
		INSERT INTO steam_libraries (steam_id, game_count, refreshed_at)
		VALUES ($1, $2, CURRENT_TIMESTAMP)
		ON CONFLICT (steam_id) DO UPDATE
			SET game_count = EXCLUDED.game_count,
				refreshed_at = EXCLUDED.refreshed_at`
	if _, err := tx.Exec(stampQuery, steamID, len(games)); err != nil {
		return fmt.Errorf("failed to stamp cached steam library. %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit cached steam library. %w", err)
	}
	return nil
}

// GetSteamLibrary returns the cached games for a Steam account. An empty result
// is ambiguous on its own — it means either "never fetched" or "fetched, and
// the library really is empty" — so pair it with GetSteamLibraryRefreshedAt.
func GetSteamLibrary(db *sql.DB, steamID string) ([]OwnedGame, error) {
	query := `
		SELECT appid, COALESCE(name, ''), playtime_forever
		FROM steam_owned_games
		WHERE steam_id = $1`
	rows, err := db.Query(query, steamID)
	if err != nil {
		return nil, fmt.Errorf("failed to query cached steam library. %w", err)
	}
	defer rows.Close()

	var games []OwnedGame
	for rows.Next() {
		var game OwnedGame
		if err := rows.Scan(&game.AppID, &game.Name, &game.PlaytimeForever); err != nil {
			return nil, fmt.Errorf("failed to scan cached steam library row. %w", err)
		}
		games = append(games, game)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read cached steam library rows. %w", err)
	}

	return games, nil
}

// GetSteamLibraryRefreshedAt reports when a library was last pulled from Steam.
// The bool is false when it has never been fetched, which is what separates a
// cold cache from a cached-but-empty library.
func GetSteamLibraryRefreshedAt(db *sql.DB, steamID string) (time.Time, bool, error) {
	var refreshedAt time.Time
	err := db.QueryRow(`SELECT refreshed_at FROM steam_libraries WHERE steam_id = $1`, steamID).Scan(&refreshedAt)
	if err == sql.ErrNoRows {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("failed to query steam library freshness. %w", err)
	}
	return refreshedAt, true, nil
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
