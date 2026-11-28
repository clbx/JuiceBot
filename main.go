package main

import (
	"database/sql"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"

	"github.com/bwmarrin/discordgo"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/clbx/juicebot/cmd"
	"github.com/clbx/juicebot/util"
)

var config util.JuiceBotConfig

// Bot parameters
var (
	GuildID        = flag.String("guild", "", "Test guild ID. If not passed - bot registers commands globally")
	BotToken       = flag.String("token", "", "Bot access token")
	RemoveCommands = flag.Bool("rmcmd", true, "Remove all commands after shutdowning or not")
	ConfigPath     = flag.String("config", "./config.yaml", "Path to the config file")
)

var s *discordgo.Session
var db *sql.DB

func init() {
	tokenEnv := os.Getenv("TOKEN")
	if tokenEnv != "" {
		log.Printf("Token loaded from Environment Variable")
		BotToken = &tokenEnv
	}

	configEnv := os.Getenv("CONFIG")
	if configEnv != "" {
		log.Printf("Config path loaded from Environment Variable")
		ConfigPath = &configEnv
	}

	postgresConfigEnv := os.Getenv("POSTGRES_URI")
	if postgresConfigEnv != "" {
		log.Printf("Postgres URI Loaded")
	}

	// Logged at boot only so a missing key is obvious in the pod logs; the
	// value itself is read where it's used and never stored on the config.
	if os.Getenv("STEAM_API_KEY") != "" {
		log.Printf("Steam API key loaded from Environment Variable")
	} else {
		log.Printf("STEAM_API_KEY is not set, Steam lookups are disabled")
	}

	//init db
	var err error
	db, err = sql.Open("pgx", postgresConfigEnv)
	if err != nil {
		log.Fatalf("Failed to connect to database, %W", err)
	}
	// A failed migration must be fatal. Carrying on would surface later as a
	// confusing "relation does not exist" on the first query instead.
	if err := util.InitDB(db); err != nil {
		log.Fatalf("Failed to initialize database: %v", err)
	}

	flag.Parse()
}

func init() {
	var err error
	s, err = discordgo.New("Bot " + *BotToken)
	if err != nil {
		log.Fatalf("Invalid bot parameters: %v", err)
	}

	// IntentsGuildVoiceStates is what populates Guild.VoiceStates, which
	// /whatareweplaying needs to see who is sitting in a voice channel. Without
	// it the gateway sends no voice state at all and the lookup comes back empty
	// rather than failing, so it's a silent wrong answer if this is dropped.
	s.Identify.Intents = discordgo.IntentsGuildMembers | discordgo.IntentsGuilds | discordgo.IntentsGuildMessages | discordgo.IntentsMessageContent | discordgo.IntentsGuildVoiceStates
	s.State.TrackMembers = true

	config = *util.NewJuiceBotConfig(*ConfigPath)

	if config.Debug {
		fmt.Printf("%+v\n", config)
	}

	log.Printf("Bot intents set to: %d", s.Identify.Intents)
}

var (
	// integerOptionMinValue          = 1.0
	// dmPermission                   = false
	// defaultMemberPermissions int64 = discordgo.PermissionManageServer

	commands = []*discordgo.ApplicationCommand{
		{
			Name:        "ping",
			Description: "pong",
		},
		cmd.DogCommand,
		cmd.ServersCommand,
		cmd.NameHistoryCommand,
		cmd.CivStatsCommand,
		cmd.WhosTurnCommand,
		cmd.WhatArePlayingCommand,
	}

	// Add commands here.
	commandHandlers = map[string]func(s *discordgo.Session, i *discordgo.InteractionCreate){
		"ping": func(s *discordgo.Session, i *discordgo.InteractionCreate) {
			ping(s, i)
		},
		"dog": func(s *discordgo.Session, i *discordgo.InteractionCreate) {
			cmd.DogAction(s, i, &config)
		},
		"servers": func(s *discordgo.Session, i *discordgo.InteractionCreate) {
			cmd.ServersAction(s, i, &config)
		},
		"namehistory": func(s *discordgo.Session, i *discordgo.InteractionCreate) {
			cmd.NameHistoryAction(s, i, &config, db)
		},
		"civstats": func(s *discordgo.Session, i *discordgo.InteractionCreate) {
			cmd.CivStatsAction(s, i, &config, db)
		},
		"whosturn": func(s *discordgo.Session, i *discordgo.InteractionCreate) {
			cmd.WhosTurnAction(s, i, &config, db)
		},
		"whatareweplaying": func(s *discordgo.Session, i *discordgo.InteractionCreate) {
			cmd.WhatArePlayingAction(s, i, &config, db)
		},
	}
)

func ping(s *discordgo.Session, i *discordgo.InteractionCreate) {
	s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Content: "pong!",
		},
	})
}

func init() {
	s.AddHandler(func(s *discordgo.Session, i *discordgo.InteractionCreate) {
		if h, ok := commandHandlers[i.ApplicationCommandData().Name]; ok {
			h(s, i)
		}
	})

	// Add Handlers here.
	// s.AddHandler(cmd.DogHandler)
	s.AddHandler(func(s *discordgo.Session, m *discordgo.MessageCreate) {
		cmd.DogHandler(s, m, &config)
	})

	s.AddHandler(func(s *discordgo.Session, m *discordgo.MessageCreate) {
		cmd.CalloutHandler(s, m, &config)
	})

	s.AddHandler(func(s *discordgo.Session, m *discordgo.GuildMemberUpdate) {
		log.Printf("GuildMemberUpdate event received - User: %s, Guild: %s, Nick: %s", m.User.ID, m.GuildID, m.Nick)
		if m.BeforeUpdate != nil {
			log.Printf("  Before: Nick=%s", m.BeforeUpdate.Nick)
		}
		cmd.NameHistoryHandler(s, m, &config, db)
	})

}

func main() {

	s.AddHandler(func(s *discordgo.Session, r *discordgo.Ready) {
		log.Printf("Logged in as: %v#%v", s.State.User.Username, s.State.User.Discriminator)
		log.Printf("Ready event - Guilds: %d", len(r.Guilds))
	})
	err := s.Open()
	if err != nil {
		log.Fatalf("Cannot open the session: %v", err)
	}

	// Start the Civ 6 turn-notification webhook server alongside the bot.
	go func() {
		mux := http.NewServeMux()
		mux.HandleFunc("POST /civ6/webhook/{secret}", cmd.Civ6WebhookHandler(s, db, &config))
		// Catch-all so any request that doesn't match the webhook route (wrong
		// method or path) is still logged — helps confirm whether Civ is
		// reaching the server at all. The specific route above takes precedence.
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			log.Printf("webhook server: unmatched %s request for %s from %s (user-agent: %q)",
				r.Method, r.URL.Path, cmd.ClientIP(r), r.UserAgent())
			// Diagnostic: show whether the proxy/ingress is forwarding the
			// originating IP at all. If these are empty, ClientIP has nothing
			// to work with and the fix is in the ingress config, not here.
			log.Printf("webhook server: forwarding headers: X-Forwarded-For=%q X-Real-IP=%q RemoteAddr=%q",
				r.Header.Get("X-Forwarded-For"), r.Header.Get("X-Real-IP"), r.RemoteAddr)
			http.NotFound(w, r)
		})
		addr := config.Civ6.ListenAddress
		if addr == "" {
			addr = ":8080"
		}
		log.Printf("Starting Civ6 webhook server on %s", addr)
		if err := http.ListenAndServe(addr, mux); err != nil {
			log.Fatalf("webhook server failed: %v", err)
		}
	}()

	log.Println("Adding commands...")
	log.Printf("%d Commands found\n", len(commands))
	registeredCommands := make([]*discordgo.ApplicationCommand, len(commands))
	for i, v := range commands {
		cmd, err := s.ApplicationCommandCreate(s.State.User.ID, *GuildID, v)
		if err != nil {
			log.Panicf("Cannot create '%v' command: %v", v.Name, err)
		}
		log.Printf("Registered %v\n", v.Name)
		registeredCommands[i] = cmd
	}

	defer s.Close()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt)
	log.Println("Press Ctrl+C to exit")
	<-stop

	if *RemoveCommands {
		log.Println("Removing commands...")
		for _, v := range registeredCommands {
			err := s.ApplicationCommandDelete(s.State.User.ID, *GuildID, v.ID)
			if err != nil {
				log.Panicf("Cannot delete '%v' command: %v", v.Name, err)
			}
			log.Printf("Removed %v\n", v.Name)
		}

	}

	log.Println("Gracefully shutting down.")
}
