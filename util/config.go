package util

import (
	"os"

	"gopkg.in/yaml.v2"
)

type JuiceBotConfig struct {
	Debug             bool     `yaml:"debug"`
	NameHistoryGuilds []string `yaml:"nameHistoryGuilds"`
	DogConfig         struct {
		DogEmote string `yaml:"dogEmote"`
	} `yaml:"dogConfig"`
	CalloutConfig struct {
		CalloutGuilds   []string `yaml:"calloutGuilds"`
		CalloutMessages []string `yaml:"calloutMessages"`
		CalloutChance   int      `yaml:"calloutChance"`
	} `yaml:"calloutConfig"`
	DB struct {
		Path string `yaml:"path"`
	} `yaml:"db"`
	Games struct {
		Channels []struct {
			GuildID   string `yaml:"guildid"`
			ChannelID string `yaml:"channelid"`
		} `yaml:"channels"`
	} `yaml:"games"`
	// The Steam API key is deliberately absent here: it's read from
	// STEAM_API_KEY only, so it can't be committed to a config file and can't
	// leak through the debug dump of this struct.
	Steam struct {
		LibraryTTLHours int `yaml:"libraryTTLHours"` // 0 means the default, see DefaultLibraryTTL
	} `yaml:"steam"`
	Civ6 struct {
		GuildID       string            `yaml:"guildid"`
		ChannelID     string            `yaml:"channelid"`
		WebhookSecret string            `yaml:"webhookSecret"`
		ListenAddress string            `yaml:"listenAddress"` // optional, default ":8080"
		Players       map[string]string `yaml:"players"`       // playerName -> discord user ID
		// AnnounceGames limits turn announcements to these game names. Empty
		// (or absent) announces every game. Turns are still recorded for every
		// game either way, so /whosturn and /civstats are unaffected.
		AnnounceGames []string `yaml:"announceGames"`
	} `yaml:"civ6"`
}

func NewJuiceBotConfig(configPath string) *JuiceBotConfig {
	data, err := os.ReadFile(configPath)
	if err != nil {
		panic(err)
	}

	var config JuiceBotConfig
	err = yaml.Unmarshal(data, &config)
	if err != nil {
		panic(err)
	}

	return &config
}
