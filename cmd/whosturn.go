package cmd

import (
	"database/sql"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/clbx/juicebot/util"
)

var WhosTurnCommand = &discordgo.ApplicationCommand{
	Name:        "whosturn",
	Description: "Shows whose turn it is",
	Options: []*discordgo.ApplicationCommandOption{
		{
			Type:        discordgo.ApplicationCommandOptionString,
			Name:        "game",
			Description: "name of the Civ 6 game (defaults to every game)",
			Required:    false,
		},
	},
}

func WhosTurnAction(s *discordgo.Session, i *discordgo.InteractionCreate, config *util.JuiceBotConfig, db *sql.DB) {
	gameName := ""
	if options := i.ApplicationCommandData().Options; len(options) > 0 {
		gameName = strings.TrimSpace(options[0].StringValue())
	}

	turns, err := util.GetCurrentCivTurns(db, gameName)
	if err != nil {
		log.Printf("whosturn: failed to get current turns for game %q: %v", gameName, err)
		respond(s, i, "Failed to retrieve the current turn")
		return
	}

	if len(turns) == 0 {
		if gameName == "" {
			respond(s, i, "No Civ 6 turns have been recorded yet")
			return
		}
		respond(s, i, unknownGameMessage(gameName, db))
		return
	}

	respond(s, i, renderWhosTurn(turns, time.Now()))
}

// renderWhosTurn reports the player we're waiting on in each game. Players are
// named by their in-game name rather than mentioned, so checking the turn
// doesn't nag anyone.
func renderWhosTurn(turns []util.CivTurn, now time.Time) string {
	if len(turns) == 1 {
		turn := turns[0]
		return fmt.Sprintf("It's %s's turn in %s — turn %d, waiting %s",
			turn.PlayerName, turn.GameName, turn.TurnNumber, formatWaiting(turn.ReceivedAt, now))
	}

	var b strings.Builder
	b.WriteString("Current turns:\n")
	for _, turn := range turns {
		fmt.Fprintf(&b, "• %s — %s (turn %d, waiting %s)\n",
			turn.GameName, turn.PlayerName, turn.TurnNumber, formatWaiting(turn.ReceivedAt, now))
	}

	return strings.TrimRight(b.String(), "\n")
}

// formatWaiting renders how long the current player has been sitting on their
// turn. A record stamped in the future (clock skew, or a backfilled row) reads
// as no wait at all rather than a negative one.
func formatWaiting(since time.Time, now time.Time) string {
	elapsed := now.Sub(since)
	if elapsed < 0 {
		elapsed = 0
	}
	return formatTurnDuration(elapsed)
}
