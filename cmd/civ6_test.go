package cmd

import (
	"testing"

	"github.com/clbx/juicebot/util"
)

func configWithAnnounceGames(games ...string) *util.JuiceBotConfig {
	config := &util.JuiceBotConfig{}
	config.Civ6.AnnounceGames = games
	return config
}

func TestCiv6GameAnnouncedUnfiltered(t *testing.T) {
	// No allowlist configured: every game announces, including the empty name
	// Civ sends when a game was never titled.
	config := configWithAnnounceGames()
	for _, gameName := range []string{"clay cloud game", "someone else's game", ""} {
		if !civ6GameAnnounced(config, gameName) {
			t.Errorf("game %q should be announced when announceGames is empty", gameName)
		}
	}
}

func TestCiv6GameAnnouncedFiltered(t *testing.T) {
	config := configWithAnnounceGames("clay cloud game", "Juice Game")

	announced := []string{
		"clay cloud game",
		"Clay Cloud Game",    // Civ preserves the case the host typed
		"  clay cloud game ", // padding from the webhook payload
		"Juice Game",
	}
	for _, gameName := range announced {
		if !civ6GameAnnounced(config, gameName) {
			t.Errorf("game %q should be announced", gameName)
		}
	}

	skipped := []string{
		"someone else's game",
		"clay cloud game 2", // a near-miss must not match
		"clay",
		"",
	}
	for _, gameName := range skipped {
		if civ6GameAnnounced(config, gameName) {
			t.Errorf("game %q should not be announced", gameName)
		}
	}
}
