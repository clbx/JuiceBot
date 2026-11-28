package cmd

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/clbx/juicebot/util"
)

const (
	steamAPIBase   = "https://api.steampowered.com"
	steamUserAgent = "juicebot (+https://github.com/clbx/juicebot)"

	// A library of a few thousand games with appinfo runs to a couple of MB.
	// This is a ceiling on a hostile or broken response, not a target.
	steamMaxResponseBytes = 32 << 20

	// DefaultLibraryTTL is how long a cached library stays fresh when the
	// config doesn't say otherwise.
	DefaultLibraryTTL = 24 * time.Hour

	// steamFetchConcurrency bounds how many libraries are pulled at once. The
	// Web API budget is generous (100k/day per key), so this is about not
	// opening an unbounded number of sockets for a large group.
	steamFetchConcurrency = 4
)

var (
	// errLibraryPrivate means the account exists but its game details are not
	// public, so there is nothing for us to read. This is a user-fixable
	// condition, not a failure, so it gets its own sentinel.
	errLibraryPrivate = errors.New("steam library is private")

	// errSteamAccountNotFound covers both a vanity name that resolves to
	// nothing and a SteamID64 that no account carries.
	errSteamAccountNotFound = errors.New("steam account not found")

	// errNoSteamAPIKey means the bot was started without a Steam key, so every
	// Steam-backed subcommand is inoperable.
	errNoSteamAPIKey = errors.New("no steam api key configured")
)

type steamClient struct {
	apiKey     string
	httpClient *http.Client
}

var (
	steamOnce   sync.Once
	steamShared *steamClient
)

// sharedSteamClient returns the process-wide Steam client. Interaction handlers
// run concurrently, so this is built under a sync.Once rather than the lazy
// nil-check pattern used for the Kubernetes client.
//
// The key comes from STEAM_API_KEY rather than the config file so it can't be
// committed alongside the rest of the settings, and so it never lands in the
// config struct that debug mode prints in full.
func sharedSteamClient() *steamClient {
	steamOnce.Do(func() {
		steamShared = &steamClient{
			apiKey: os.Getenv("STEAM_API_KEY"),
			// Not http.DefaultClient, which has no timeout at all.
			httpClient: &http.Client{Timeout: 30 * time.Second},
		}
	})
	return steamShared
}

// configured reports whether a Steam key is available at all, so a command can
// say so up front instead of failing one call in.
func (c *steamClient) configured() bool {
	return c.apiKey != ""
}

// libraryTTL resolves the configured cache lifetime, falling back to the
// default when it's unset or nonsensical.
func libraryTTL(config *util.JuiceBotConfig) time.Duration {
	if config.Steam.LibraryTTLHours <= 0 {
		return DefaultLibraryTTL
	}
	return time.Duration(config.Steam.LibraryTTLHours) * time.Hour
}

var steamKeyParamRe = regexp.MustCompile(`([?&]key=)[^&]*`)

// redactKey strips the API key out of a URL so it can be logged. Every log line
// carrying a Steam URL has to go through this.
func redactKey(rawURL string) string {
	return steamKeyParamRe.ReplaceAllString(rawURL, "${1}REDACTED")
}

// get fetches a Steam API URL and returns the raw body. Parsing is deliberately
// left to the caller's pure parser so that every response shape can be tested
// from a fixture without a network or an HTTP mock.
func (c *steamClient) get(ctx context.Context, rawURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to build steam request for %s. %w", redactKey(rawURL), err)
	}
	req.Header.Set("User-Agent", steamUserAgent)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("steam request to %s failed. %w", redactKey(rawURL), err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, steamMaxResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("failed to read steam response from %s. %w", redactKey(rawURL), err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("steam returned %s for %s", resp.Status, redactKey(rawURL))
	}

	return body, nil
}

// steamInputKind says how a /register argument identified an account.
type steamInputKind int

const (
	steamInputID steamInputKind = iota
	steamInputVanity
)

var (
	steamID64Re = regexp.MustCompile(`^[0-9]{17}$`)
	// Steam custom URLs are 2-32 characters of alphanumerics, underscores,
	// hyphens and periods.
	steamVanityRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{2,32}$`)
)

// parseSteamAccountInput classifies a /register argument as either a SteamID64
// or a vanity name, accepting a bare value or a full profile URL in either
// form. It is pure, so every input shape is covered by a unit test.
func parseSteamAccountInput(raw string) (steamInputKind, string, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return 0, "", errors.New("give me a SteamID64, a vanity name, or a profile URL")
	}

	// Pull the interesting segment out of a profile URL. The scheme is
	// optional, since people paste "steamcommunity.com/id/name" just as often.
	if idx := strings.Index(strings.ToLower(value), "steamcommunity.com/"); idx != -1 {
		path := strings.Trim(value[idx+len("steamcommunity.com/"):], "/")
		segments := strings.Split(path, "/")
		if len(segments) < 2 || segments[1] == "" {
			return 0, "", fmt.Errorf("that looks like a Steam URL but I can't find the profile in it: %q", raw)
		}
		switch strings.ToLower(segments[0]) {
		case "profiles":
			if !steamID64Re.MatchString(segments[1]) {
				return 0, "", fmt.Errorf("%q doesn't contain a valid SteamID64", raw)
			}
			return steamInputID, segments[1], nil
		case "id":
			if !steamVanityRe.MatchString(segments[1]) {
				return 0, "", fmt.Errorf("%q doesn't contain a valid Steam vanity name", raw)
			}
			return steamInputVanity, segments[1], nil
		default:
			return 0, "", fmt.Errorf("that Steam URL doesn't point at a profile: %q", raw)
		}
	}

	if steamID64Re.MatchString(value) {
		return steamInputID, value, nil
	}
	if steamVanityRe.MatchString(value) {
		return steamInputVanity, value, nil
	}
	return 0, "", fmt.Errorf("%q isn't a SteamID64, a vanity name, or a profile URL", raw)
}

// resolveVanityURL turns a Steam custom URL name into a SteamID64.
func (c *steamClient) resolveVanityURL(ctx context.Context, vanity string) (string, error) {
	if c.apiKey == "" {
		return "", errNoSteamAPIKey
	}
	params := url.Values{}
	params.Set("key", c.apiKey)
	params.Set("vanityurl", vanity)
	body, err := c.get(ctx, steamAPIBase+"/ISteamUser/ResolveVanityURL/v1/?"+params.Encode())
	if err != nil {
		return "", err
	}
	return parseResolveVanityURL(body)
}

// parseResolveVanityURL reads a ResolveVanityURL response. Steam signals a miss
// with a success code other than 1 (42 means "no match"), not an HTTP error.
func parseResolveVanityURL(body []byte) (string, error) {
	var payload struct {
		Response struct {
			SteamID string `json:"steamid"`
			Success int    `json:"success"`
		} `json:"response"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", fmt.Errorf("failed to parse steam vanity URL response. %w", err)
	}
	if payload.Response.Success != 1 || payload.Response.SteamID == "" {
		return "", errSteamAccountNotFound
	}
	return payload.Response.SteamID, nil
}

// steamPlayer is the subset of a Steam profile summary we care about.
type steamPlayer struct {
	SteamID     string
	PersonaName string
	ProfileURL  string
	// Visibility is Steam's communityvisibilitystate: 3 is public, 1 is
	// private or friends-only. Note this describes the *profile*, not the
	// separate game-details setting that governs library access.
	Visibility int
}

// playerSummary looks up one account, which is also how a raw SteamID64 gets
// validated: a nonexistent ID comes back as an empty player list.
func (c *steamClient) playerSummary(ctx context.Context, steamID string) (steamPlayer, error) {
	if c.apiKey == "" {
		return steamPlayer{}, errNoSteamAPIKey
	}
	params := url.Values{}
	params.Set("key", c.apiKey)
	params.Set("steamids", steamID)
	body, err := c.get(ctx, steamAPIBase+"/ISteamUser/GetPlayerSummaries/v2/?"+params.Encode())
	if err != nil {
		return steamPlayer{}, err
	}
	players, err := parsePlayerSummaries(body)
	if err != nil {
		return steamPlayer{}, err
	}
	if len(players) == 0 {
		return steamPlayer{}, errSteamAccountNotFound
	}
	return players[0], nil
}

// parsePlayerSummaries reads a GetPlayerSummaries response. An empty players
// array is Steam's way of saying no such account, so the caller treats a
// zero-length result as not-found rather than as an error here.
func parsePlayerSummaries(body []byte) ([]steamPlayer, error) {
	var payload struct {
		Response struct {
			Players []struct {
				SteamID                  string `json:"steamid"`
				PersonaName              string `json:"personaname"`
				ProfileURL               string `json:"profileurl"`
				CommunityVisibilityState int    `json:"communityvisibilitystate"`
			} `json:"players"`
		} `json:"response"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("failed to parse steam player summaries. %w", err)
	}

	players := make([]steamPlayer, 0, len(payload.Response.Players))
	for _, p := range payload.Response.Players {
		players = append(players, steamPlayer{
			SteamID:     p.SteamID,
			PersonaName: p.PersonaName,
			ProfileURL:  p.ProfileURL,
			Visibility:  p.CommunityVisibilityState,
		})
	}
	return players, nil
}

// ownedGames pulls an account's library straight from Steam, bypassing the
// cache. include_appinfo is what supplies game names, which is why no second
// endpoint is ever needed.
func (c *steamClient) ownedGames(ctx context.Context, steamID string) ([]util.OwnedGame, error) {
	if c.apiKey == "" {
		return nil, errNoSteamAPIKey
	}
	params := url.Values{}
	params.Set("key", c.apiKey)
	params.Set("steamid", steamID)
	params.Set("include_appinfo", "1")
	params.Set("include_played_free_games", "1")
	params.Set("format", "json")
	body, err := c.get(ctx, steamAPIBase+"/IPlayerService/GetOwnedGames/v1/?"+params.Encode())
	if err != nil {
		return nil, err
	}
	return parseOwnedGames(body)
}

// parseOwnedGames reads a GetOwnedGames response.
//
// A private library is reported as a bare {"response":{}} rather than an error,
// which is indistinguishable from an empty library unless you look at whether
// game_count was present at all — hence the pointer.
func parseOwnedGames(body []byte) ([]util.OwnedGame, error) {
	var payload struct {
		Response struct {
			GameCount *int `json:"game_count"`
			Games     []struct {
				AppID           int64  `json:"appid"`
				Name            string `json:"name"`
				PlaytimeForever int    `json:"playtime_forever"`
			} `json:"games"`
		} `json:"response"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("failed to parse steam owned games. %w", err)
	}
	if payload.Response.GameCount == nil && payload.Response.Games == nil {
		return nil, errLibraryPrivate
	}

	games := make([]util.OwnedGame, 0, len(payload.Response.Games))
	for _, g := range payload.Response.Games {
		if g.AppID == 0 {
			continue
		}
		name := g.Name
		if name == "" {
			// Rare, but a nameless row would render as a blank table cell.
			name = "App " + strconv.FormatInt(g.AppID, 10)
		}
		games = append(games, util.OwnedGame{
			AppID:           g.AppID,
			Name:            name,
			PlaytimeForever: g.PlaytimeForever,
		})
	}
	return games, nil
}

// resolveSteamAccount turns a /register argument into a validated account,
// resolving a vanity name through Steam when necessary.
func (c *steamClient) resolveSteamAccount(ctx context.Context, raw string) (steamPlayer, error) {
	kind, value, err := parseSteamAccountInput(raw)
	if err != nil {
		return steamPlayer{}, err
	}

	steamID := value
	if kind == steamInputVanity {
		steamID, err = c.resolveVanityURL(ctx, value)
		if err != nil {
			return steamPlayer{}, err
		}
	}

	// Always summarise: it validates a raw ID64 and gets us a persona name to
	// label the account with.
	return c.playerSummary(ctx, steamID)
}

// libraryFor returns an account's games, preferring the Postgres cache unless
// it has gone stale or a refresh was explicitly asked for. The returned time is
// when the data was pulled, and the bool reports whether that pull just
// happened (that is, whether Steam was actually hit).
func libraryFor(ctx context.Context, c *steamClient, db *sql.DB, steamID string, ttl time.Duration, force bool) ([]util.OwnedGame, time.Time, bool, error) {
	if !force {
		refreshedAt, ok, err := util.GetSteamLibraryRefreshedAt(db, steamID)
		if err != nil {
			return nil, time.Time{}, false, err
		}
		if ok && time.Since(refreshedAt) < ttl {
			games, err := util.GetSteamLibrary(db, steamID)
			if err != nil {
				return nil, time.Time{}, false, err
			}
			return games, refreshedAt, false, nil
		}
	}

	games, err := c.ownedGames(ctx, steamID)
	if err != nil {
		return nil, time.Time{}, false, err
	}
	if err := util.ReplaceSteamLibrary(db, steamID, games); err != nil {
		// The fetch worked, so answer from it rather than failing the whole
		// comparison over a cache write.
		log.Printf("whatareweplaying: failed to cache library for %s: %v", steamID, err)
	}
	return games, time.Now(), true, nil
}
