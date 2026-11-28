package cmd

import (
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/bwmarrin/discordgo"
	"github.com/clbx/juicebot/util"
)

// Civ6Payload is the body Civ 6 "Play By Cloud" POSTs when it becomes a
// player's turn. It uses the legacy IFTTT-style value1/value2/value3 fields:
//
//	value1 = game name, value2 = player name, value3 = turn number (as a string)
//
// Pointers are used so missing fields can be distinguished from empty strings.
type Civ6Payload struct {
	Value1 *string `json:"value1"`
	Value2 *string `json:"value2"`
	Value3 *string `json:"value3"`
}

// Civ6WebhookHandler returns an http.HandlerFunc that receives Civ 6 turn
// notifications, logs each turn to the DB, and announces it in the configured
// Discord channel (pinging the mapped player). Requests whose {secret} path
// segment doesn't match the configured secret are rejected with 404.
func Civ6WebhookHandler(s *discordgo.Session, db *sql.DB, config *util.JuiceBotConfig) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Log every inbound request so we can confirm Civ is reaching the endpoint.
		// Note: the URL path contains the secret, so we deliberately do not log it.
		log.Printf("civ6 webhook: received %s request from %s (user-agent: %q)",
			r.Method, ClientIP(r), r.UserAgent())

		// Authenticate via the secret embedded in the URL path.
		secret := r.PathValue("secret")
		if config.Civ6.WebhookSecret == "" ||
			subtle.ConstantTimeCompare([]byte(secret), []byte(config.Civ6.WebhookSecret)) != 1 {
			http.NotFound(w, r)
			return
		}

		body, err := io.ReadAll(r.Body)
		if err != nil {
			log.Printf("civ6 webhook: failed to read body: %v", err)
			http.Error(w, "failed to read body", http.StatusBadRequest)
			return
		}

		// Debugging: log the raw body of every authenticated request.
		log.Printf("civ6 webhook: request body: %s", string(body))

		var payload Civ6Payload
		turnNumber := 0
		if err := json.Unmarshal(body, &payload); err == nil &&
			payload.Value1 != nil && payload.Value2 != nil && payload.Value3 != nil {
			if n, convErr := strconv.Atoi(*payload.Value3); convErr == nil {
				turnNumber = n
			} else {
				payload.Value3 = nil // mark as malformed below
			}
		}

		// Anything that isn't the expected 3-field numeric shape: dump the raw
		// JSON into the channel so a human can see what Civ actually sent.
		if payload.Value1 == nil || payload.Value2 == nil || payload.Value3 == nil {
			dump := fmt.Sprintf("Received unexpected Civ6 webhook payload:\n```json\n%s\n```", string(body))
			if _, sendErr := s.ChannelMessageSend(config.Civ6.ChannelID, dump); sendErr != nil {
				log.Printf("civ6 webhook: failed to post malformed-payload dump: %v", sendErr)
			}
			w.WriteHeader(http.StatusOK)
			return
		}

		gameName := *payload.Value1
		playerName := *payload.Value2

		inserted, err := util.AddCivTurn(db, util.CivTurnEntry{
			GameName:   gameName,
			PlayerName: playerName,
			TurnNumber: turnNumber,
		})
		if err != nil {
			// Fail open: if we can't reach the DB we'd rather risk a duplicate
			// announcement than silently drop a turn notification.
			log.Printf("civ6 webhook: failed to log turn, announcing anyway: %v", err)
		} else if !inserted {
			// Duplicate delivery of a turn we've already announced: skip Discord.
			log.Printf("civ6 webhook: duplicate turn (game=%q player=%q turn=%d), skipping announcement",
				gameName, playerName, turnNumber)
			w.WriteHeader(http.StatusOK)
			return
		}

		// An allowlist, when configured, keeps a shared webhook endpoint from
		// announcing games this deployment doesn't care about. The turn is
		// already logged above, so /whosturn and /civstats still see it.
		if !civ6GameAnnounced(config, gameName) {
			log.Printf("civ6 webhook: game %q is not in announceGames, skipping announcement", gameName)
			w.WriteHeader(http.StatusOK)
			return
		}

		// Build the announcement, pinging the mapped Discord user if we know them.
		var allowedMentions *discordgo.MessageAllowedMentions
		playerRef := playerName
		if discordID, ok := config.Civ6.Players[playerName]; ok && discordID != "" {
			playerRef = fmt.Sprintf("<@%s>", discordID)
			allowedMentions = &discordgo.MessageAllowedMentions{
				Users: []string{discordID},
			}
		} else {
			log.Printf("civ6 webhook: no Discord user mapped for player %q, falling back to game username", playerName)
		}

		content := fmt.Sprintf("%s, it's your turn!\nGame: %s · Turn: %d", playerRef, gameName, turnNumber)
		if _, err := s.ChannelMessageSendComplex(config.Civ6.ChannelID, &discordgo.MessageSend{
			Content:         content,
			AllowedMentions: allowedMentions,
		}); err != nil {
			log.Printf("civ6 webhook: failed to send turn announcement: %v", err)
		}

		w.WriteHeader(http.StatusOK)
	}
}

// civ6GameAnnounced reports whether turns in gameName should be announced in
// Discord. With no announceGames configured every game is announced; otherwise
// only the listed ones are. Names are compared case-insensitively and ignoring
// surrounding whitespace, since they're typed by hand into both the Civ game
// setup and the config file.
func civ6GameAnnounced(config *util.JuiceBotConfig, gameName string) bool {
	if len(config.Civ6.AnnounceGames) == 0 {
		return true
	}

	for _, allowed := range config.Civ6.AnnounceGames {
		if strings.EqualFold(strings.TrimSpace(allowed), strings.TrimSpace(gameName)) {
			return true
		}
	}

	return false
}

// ClientIP returns the originating client address, preferring the
// X-Forwarded-For / X-Real-IP headers set by a reverse proxy or ingress
// controller over r.RemoteAddr (which is only the immediate peer, e.g. the
// load balancer). These headers are client-supplied and can be spoofed, so
// this is for diagnostics only, not access control.
func ClientIP(r *http.Request) string {
	// X-Forwarded-For is a comma-separated list "client, proxy1, proxy2";
	// the first entry is the original client.
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		if first, _, found := strings.Cut(xff, ","); found {
			return strings.TrimSpace(first)
		}
		return strings.TrimSpace(xff)
	}
	if xrip := r.Header.Get("X-Real-IP"); xrip != "" {
		return strings.TrimSpace(xrip)
	}
	return r.RemoteAddr
}
