package cmd

import (
	"database/sql"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/clbx/juicebot/util"
)

var CivStatsCommand = &discordgo.ApplicationCommand{
	Name:        "civstats",
	Description: "Shows turn-time stats for a Civ 6 game",
	Options: []*discordgo.ApplicationCommandOption{
		{
			Type:        discordgo.ApplicationCommandOptionString,
			Name:        "game",
			Description: "name of the Civ 6 game",
			Required:    true,
		},
	},
}

// playerStats is the accumulated turn times for one player in one game.
type playerStats struct {
	Player string
	Total  time.Duration
	Turns  int
}

// turnSample is a single measured turn: how long it took, and whose/which it was.
type turnSample struct {
	Player     string
	TurnNumber int
	Duration   time.Duration
}

// civGameStats is everything /civstats reports for one game.
type civGameStats struct {
	GameName   string
	Players    []playerStats // ranked fastest average first
	Total      time.Duration // every measured turn added up
	Fastest    turnSample
	Slowest    turnSample
	Counted    int // turn pairs that produced a measurement
	Skipped    int // turn pairs rejected as unreliable
	LatestTurn int
}

// average is the mean length of a measured turn across every player.
func (g civGameStats) average() time.Duration {
	if g.Counted == 0 {
		return 0
	}
	return g.Total / time.Duration(g.Counted)
}

// computeCivGameStats measures how long each player took on their turns.
//
// A turn's length is the gap between "it's your turn" and the notification that
// it became the *next* player's turn, so a measurement needs both records. The
// webhook log is known to be incomplete (missing rows early on, and the odd
// dropped delivery since), and a missing row would otherwise silently charge one
// player for two players' thinking time. So every consecutive pair of records is
// checked for adjacency and skipped unless we're confident nothing is missing
// between them:
//
//   - the second record must be from the same turn, or the turn right after it
//     (which is how the last player of a turn hands off to the first player of
//     the next one), and
//   - the second player must be the one who normally follows the first.
//
// "Normally follows" is derived from the data itself rather than configured:
// Civ's turn order is fixed, so for each player the most frequently observed
// next player is their real successor, and pairs that don't match it have a
// record missing in between. Pairs are skipped, never guessed at — a player
// eliminated mid-game shifts the order and costs their predecessor some
// samples, which is reported in the footer rather than papered over.
func computeCivGameStats(turns []util.CivTurn) civGameStats {
	stats := civGameStats{}
	if len(turns) == 0 {
		return stats
	}

	stats.GameName = turns[0].GameName
	for _, turn := range turns {
		if turn.TurnNumber > stats.LatestTurn {
			stats.LatestTurn = turn.TurnNumber
		}
	}

	successors := deriveSuccessors(turns)
	byPlayer := map[string]*playerStats{}

	for i := 0; i < len(turns)-1; i++ {
		current, next := turns[i], turns[i+1]

		// Whole missing turns, or records that arrived out of order, can't be
		// measured against each other.
		gap := next.TurnNumber - current.TurnNumber
		duration := next.ReceivedAt.Sub(current.ReceivedAt)
		if gap < 0 || gap > 1 || duration <= 0 {
			stats.Skipped++
			continue
		}

		// Someone other than the expected next player means a record between
		// these two never made it into the DB.
		if successors[current.PlayerName] != next.PlayerName {
			stats.Skipped++
			continue
		}

		stats.Counted++
		stats.Total += duration
		sample := turnSample{
			Player:     current.PlayerName,
			TurnNumber: current.TurnNumber,
			Duration:   duration,
		}

		player, ok := byPlayer[current.PlayerName]
		if !ok {
			player = &playerStats{Player: current.PlayerName}
			byPlayer[current.PlayerName] = player
		}
		player.Total += duration
		player.Turns++

		if stats.Fastest.Duration == 0 || sample.Duration < stats.Fastest.Duration {
			stats.Fastest = sample
		}
		if sample.Duration > stats.Slowest.Duration {
			stats.Slowest = sample
		}
	}

	for _, player := range byPlayer {
		stats.Players = append(stats.Players, *player)
	}
	// Fastest average first; player name breaks ties so the table is stable.
	sort.Slice(stats.Players, func(a, b int) bool {
		if stats.Players[a].average() != stats.Players[b].average() {
			return stats.Players[a].average() < stats.Players[b].average()
		}
		return stats.Players[a].Player < stats.Players[b].Player
	})

	return stats
}

func (p playerStats) average() time.Duration {
	if p.Turns == 0 {
		return 0
	}
	return p.Total / time.Duration(p.Turns)
}

// deriveSuccessors returns each player's most frequently observed next player,
// which for Civ's fixed turn order is the player who really follows them. Pairs
// that straddle a missing turn number are ignored, since they say nothing about
// the order.
func deriveSuccessors(turns []util.CivTurn) map[string]string {
	counts := map[string]map[string]int{}
	for i := 0; i < len(turns)-1; i++ {
		current, next := turns[i], turns[i+1]
		if gap := next.TurnNumber - current.TurnNumber; gap < 0 || gap > 1 {
			continue
		}
		if current.PlayerName == next.PlayerName {
			continue
		}
		if counts[current.PlayerName] == nil {
			counts[current.PlayerName] = map[string]int{}
		}
		counts[current.PlayerName][next.PlayerName]++
	}

	successors := map[string]string{}
	for player, observed := range counts {
		best, bestCount := "", 0
		for candidate, count := range observed {
			// Name comparison only breaks ties, keeping the result deterministic.
			if count > bestCount || (count == bestCount && candidate < best) {
				best, bestCount = candidate, count
			}
		}
		successors[player] = best
	}

	return successors
}

func CivStatsAction(s *discordgo.Session, i *discordgo.InteractionCreate, config *util.JuiceBotConfig, db *sql.DB) {
	gameName := strings.TrimSpace(i.ApplicationCommandData().Options[0].StringValue())

	turns, err := util.GetCivTurns(db, gameName)
	if err != nil {
		log.Printf("civstats: failed to get turns for game %q: %v", gameName, err)
		respond(s, i, "Failed to retrieve turn history")
		return
	}

	if len(turns) == 0 {
		respond(s, i, unknownGameMessage(gameName, db))
		return
	}

	respond(s, i, renderCivGameStats(computeCivGameStats(turns)))
}

// unknownGameMessage explains that a game has no recorded turns, listing the
// games that do so a typo is easy to spot.
func unknownGameMessage(gameName string, db *sql.DB) string {
	message := fmt.Sprintf("No recorded turns for a game called %q", gameName)
	games, err := util.ListCivGames(db)
	if err != nil {
		log.Printf("civstats: failed to list games: %v", err)
		return message
	}
	if len(games) == 0 {
		return "No Civ 6 turns have been recorded yet"
	}
	return message + "\nGames with recorded turns: " + strings.Join(games, ", ")
}

func renderCivGameStats(stats civGameStats) string {
	if len(stats.Players) == 0 {
		return fmt.Sprintf("Found turns for %s, but none of them could be timed. "+
			"A turn is only measured when the record for the following player's turn exists too.",
			stats.GameName)
	}

	const divider = "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━\n"

	var b strings.Builder
	b.WriteString("```\n")
	fmt.Fprintf(&b, "Civ Stats — %s\n", truncate(stats.GameName, 30))
	b.WriteString(divider)
	fmt.Fprintf(&b, "%-3s%-18s%-11s%s\n", "#", "Player", "Average", "Turns")
	b.WriteString(divider)

	for rank, player := range stats.Players {
		fmt.Fprintf(&b, "%-3d%-18s%-11s%d\n",
			rank+1,
			truncate(player.Player, 17),
			formatTurnDuration(player.average()),
			player.Turns)
	}

	b.WriteString(divider)
	fmt.Fprintf(&b, "Overall average: %s\n", formatTurnDuration(stats.average()))
	fmt.Fprintf(&b, "Fastest turn: %s — %s (turn %d)\n",
		formatTurnDuration(stats.Fastest.Duration), stats.Fastest.Player, stats.Fastest.TurnNumber)
	fmt.Fprintf(&b, "Slowest turn: %s — %s (turn %d)\n",
		formatTurnDuration(stats.Slowest.Duration), stats.Slowest.Player, stats.Slowest.TurnNumber)
	b.WriteString("\n")
	fmt.Fprintf(&b, "Timed %d of %d turns · latest recorded turn %d\n",
		stats.Counted, stats.Counted+stats.Skipped, stats.LatestTurn)
	b.WriteString("```")

	return b.String()
}

// formatTurnDuration renders a turn length at two units of precision, which is
// all that's meaningful for turns that range from seconds to days. A zero
// smaller unit is dropped, so it reads "3h" rather than "3h 0m".
func formatTurnDuration(d time.Duration) string {
	var large, small int
	var largeUnit, smallUnit string
	switch {
	case d >= 24*time.Hour:
		large, small = int(d.Hours())/24, int(d.Hours())%24
		largeUnit, smallUnit = "d", "h"
	case d >= time.Hour:
		large, small = int(d.Minutes())/60, int(d.Minutes())%60
		largeUnit, smallUnit = "h", "m"
	case d >= time.Minute:
		large, small = int(d.Seconds())/60, int(d.Seconds())%60
		largeUnit, smallUnit = "m", "s"
	default:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	if small == 0 {
		return fmt.Sprintf("%d%s", large, largeUnit)
	}
	return fmt.Sprintf("%d%s %d%s", large, largeUnit, small, smallUnit)
}

func truncate(s string, max int) string {
	if len(s) > max {
		return s[:max]
	}
	return s
}

// respond replies to a slash command with plain text. Mentions are explicitly
// whitelisted to nothing — a zero-value MessageAllowedMentions allows none — so
// player names echoed out of the game or the DB can never ping anyone.
func respond(s *discordgo.Session, i *discordgo.InteractionCreate, content string) {
	err := s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Content:         content,
			AllowedMentions: &discordgo.MessageAllowedMentions{},
		},
	})
	if err != nil {
		log.Printf("failed to respond to %s interaction: %v", i.ApplicationCommandData().Name, err)
	}
}
