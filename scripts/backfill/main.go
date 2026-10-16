// Command backfill reconstructs civ_turns rows from JuiceBot's own turn
// announcements in a Discord channel, for when the database was unavailable and
// dropped inserts while the webhook still posted to Discord.
//
// It does NOT connect to Postgres. It reads the channel history, parses each
// turn announcement back into (game_name, turn_number, player_name), uses the
// Discord message timestamp as received_at, and prints a single large
// INSERT ... ON CONFLICT DO NOTHING statement to stdout. Review it, then run it
// against the database yourself. Progress/warnings go to stderr so stdout stays
// pure SQL.
//
// Usage:
//
//	go run ./scripts/backfill -channel <id> [-config ./config.yaml] > backfill.sql
//
// The bot token is read from the TOKEN env var, or the ./token file otherwise.
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/clbx/juicebot/util"
)

// These mirror the announcement format produced by cmd.Civ6WebhookHandler:
//
//	<playerRef>, it's your turn!
//	Game: <gameName> · Turn: <n>
//
// where playerRef is either a plain player name or a <@discordID> mention.
var (
	headLineRe = regexp.MustCompile(`(?m)^(.+?), it's your turn!\s*$`)
	turnLineRe = regexp.MustCompile(`(?m)^Game:\s+(.+?)\s+·\s+Turn:\s+(\d+)\s*$`)
	mentionRe  = regexp.MustCompile(`^<@!?(\d+)>$`)
)

func main() {
	channelFlag := flag.String("channel", "", "Discord channel ID to read (defaults to civ6.channelid from config)")
	configPath := flag.String("config", "./config.yaml", "Path to the config file (used for the player mention map)")
	flag.Parse()

	token := strings.TrimSpace(os.Getenv("TOKEN"))
	if token == "" {
		data, err := os.ReadFile("token")
		if err != nil {
			log.Fatalf("no TOKEN env var and could not read ./token file: %v", err)
		}
		token = strings.TrimSpace(string(data))
	}

	// Config is optional here; it only supplies the discordID -> playerName
	// reverse map for resolving @-mentions back to Civ player names.
	idToName := map[string]string{}
	channelID := *channelFlag
	if config := tryLoadConfig(*configPath); config != nil {
		for name, id := range config.Civ6.Players {
			idToName[id] = name
		}
		if channelID == "" {
			channelID = config.Civ6.ChannelID
		}
	}
	if channelID == "" {
		log.Fatal("no channel ID: pass -channel or set civ6.channelid in the config")
	}

	dg, err := discordgo.New("Bot " + token)
	if err != nil {
		log.Fatalf("failed to create Discord session: %v", err)
	}
	// Identify the bot so we only parse its own messages (REST call; no gateway).
	botUser, err := dg.User("@me")
	if err != nil {
		log.Fatalf("failed to fetch bot user: %v", err)
	}
	log.Printf("reading channel %s as %s#%s", channelID, botUser.Username, botUser.Discriminator)

	var (
		values   []string
		beforeID string
		scanned  int
		parsed   int
		skipped  int
	)
	for {
		msgs, err := dg.ChannelMessages(channelID, 100, beforeID, "", "")
		if err != nil {
			log.Fatalf("failed to fetch channel messages: %v", err)
		}
		if len(msgs) == 0 {
			break
		}

		for _, m := range msgs {
			beforeID = m.ID // messages come newest-first; page backwards
			scanned++

			if m.Author == nil || m.Author.ID != botUser.ID {
				continue
			}

			head := headLineRe.FindStringSubmatch(m.Content)
			turn := turnLineRe.FindStringSubmatch(m.Content)
			if head == nil || turn == nil {
				continue // not a turn announcement (e.g. a malformed-payload dump)
			}
			parsed++

			playerRef := head[1]
			gameName := turn[1]
			turnNumber, err := strconv.Atoi(turn[2])
			if err != nil {
				log.Printf("skip message %s: bad turn number %q", m.ID, turn[2])
				skipped++
				continue
			}

			playerName := playerRef
			if mm := mentionRe.FindStringSubmatch(playerRef); mm != nil {
				name, ok := idToName[mm[1]]
				if !ok {
					// Can't recover the original Civ player name; emit a comment
					// so the row isn't silently lost and can be filled in by hand.
					values = append(values, fmt.Sprintf(
						"  -- UNRESOLVED mention <@%s>: game=%s turn=%d at=%s (fill in player_name)",
						mm[1], sqlStr(gameName), turnNumber, m.Timestamp.Format(time.RFC3339)))
					log.Printf("unresolved mention <@%s> in message %s; emitted as comment", mm[1], m.ID)
					skipped++
					continue
				}
				playerName = name
			}

			values = append(values, fmt.Sprintf("  (%s, %d, %s, %s)",
				sqlStr(gameName), turnNumber, sqlStr(playerName), sqlStr(m.Timestamp.Format(time.RFC3339))))
		}

		if len(msgs) < 100 {
			break // last page
		}
	}

	log.Printf("done: scanned=%d announcements_parsed=%d rows=%d skipped=%d",
		scanned, parsed, len(values)-skipped, skipped)

	// Oldest-first reads more naturally than Discord's newest-first order.
	reverse(values)
	emitSQL(values)
}

// emitSQL writes a single multi-row INSERT to stdout. Comment-only entries
// (unresolved mentions) are grouped at the end so they don't break the VALUES
// list syntax.
func emitSQL(values []string) {
	var rows, comments []string
	for _, v := range values {
		if strings.HasPrefix(strings.TrimSpace(v), "--") {
			comments = append(comments, v)
		} else {
			rows = append(rows, v)
		}
	}

	if len(rows) == 0 {
		fmt.Println("-- No turn announcements found to backfill.")
	} else {
		fmt.Println("INSERT INTO civ_turns (game_name, turn_number, player_name, received_at) VALUES")
		fmt.Println(strings.Join(rows, ",\n"))
		fmt.Println("ON CONFLICT (game_name, turn_number, player_name) DO NOTHING;")
	}

	if len(comments) > 0 {
		fmt.Println("\n-- The following announcements used an @-mention that could not be")
		fmt.Println("-- resolved to a Civ player name (not in config civ6.players):")
		fmt.Println(strings.Join(comments, "\n"))
	}
}

// sqlStr returns a single-quoted, escaped SQL string literal.
func sqlStr(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func reverse(s []string) {
	for i, j := 0, len(s)-1; i < j; i, j = i+1, j-1 {
		s[i], s[j] = s[j], s[i]
	}
}

// tryLoadConfig loads the config if present, returning nil (with a warning) if
// it can't be read, since the config is optional for SQL generation.
func tryLoadConfig(path string) *util.JuiceBotConfig {
	if _, err := os.Stat(path); err != nil {
		log.Printf("config %q not found; proceeding without a mention map", path)
		return nil
	}
	return util.NewJuiceBotConfig(path)
}
