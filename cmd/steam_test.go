package cmd

import (
	"errors"
	"testing"
)

func TestParseSteamAccountInput(t *testing.T) {
	tests := []struct {
		name      string
		input     string
		wantKind  steamInputKind
		wantValue string
		wantErr   bool
	}{
		{name: "bare steamid64", input: "76561197960287930", wantKind: steamInputID, wantValue: "76561197960287930"},
		{name: "steamid64 with whitespace", input: "  76561197960287930\n", wantKind: steamInputID, wantValue: "76561197960287930"},
		{name: "bare vanity", input: "clbx", wantKind: steamInputVanity, wantValue: "clbx"},
		{name: "vanity with punctuation", input: "some_guy-99", wantKind: steamInputVanity, wantValue: "some_guy-99"},
		{name: "profiles url", input: "https://steamcommunity.com/profiles/76561197960287930", wantKind: steamInputID, wantValue: "76561197960287930"},
		{name: "profiles url trailing slash", input: "https://steamcommunity.com/profiles/76561197960287930/", wantKind: steamInputID, wantValue: "76561197960287930"},
		{name: "id url", input: "https://steamcommunity.com/id/clbx/", wantKind: steamInputVanity, wantValue: "clbx"},
		{name: "id url no scheme", input: "steamcommunity.com/id/clbx", wantKind: steamInputVanity, wantValue: "clbx"},
		{name: "id url http", input: "http://steamcommunity.com/id/clbx", wantKind: steamInputVanity, wantValue: "clbx"},
		{name: "id url with subpath", input: "https://steamcommunity.com/id/clbx/games/?tab=all", wantKind: steamInputVanity, wantValue: "clbx"},
		// A 16 or 18 digit number is not a SteamID64; it falls through to the
		// vanity rule, which is the right guess for a numeric custom URL.
		{name: "sixteen digits is vanity", input: "7656119796028793", wantKind: steamInputVanity, wantValue: "7656119796028793"},
		{name: "empty", input: "", wantErr: true},
		{name: "whitespace only", input: "   ", wantErr: true},
		{name: "single char too short for vanity", input: "x", wantErr: true},
		{name: "illegal characters", input: "not a name!", wantErr: true},
		{name: "steam url with no profile", input: "https://steamcommunity.com/app/440", wantErr: true},
		{name: "steam url truncated", input: "https://steamcommunity.com/id/", wantErr: true},
		{name: "profiles url with bad id", input: "https://steamcommunity.com/profiles/notanid", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			kind, value, err := parseSteamAccountInput(tt.input)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("parseSteamAccountInput(%q) = (%v, %q, nil), want error", tt.input, kind, value)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseSteamAccountInput(%q) returned unexpected error: %v", tt.input, err)
			}
			if kind != tt.wantKind || value != tt.wantValue {
				t.Errorf("parseSteamAccountInput(%q) = (%v, %q), want (%v, %q)", tt.input, kind, value, tt.wantKind, tt.wantValue)
			}
		})
	}
}

func TestParseResolveVanityURL(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		want    string
		wantErr error
	}{
		{
			name: "hit",
			body: `{"response":{"steamid":"76561197960287930","success":1}}`,
			want: "76561197960287930",
		},
		{
			name:    "no match",
			body:    `{"response":{"success":42,"message":"No match"}}`,
			wantErr: errSteamAccountNotFound,
		},
		{
			// Success without an id is nonsense; treat it as a miss rather than
			// linking someone to an empty SteamID.
			name:    "success but empty id",
			body:    `{"response":{"steamid":"","success":1}}`,
			wantErr: errSteamAccountNotFound,
		},
		{
			name:    "empty response object",
			body:    `{"response":{}}`,
			wantErr: errSteamAccountNotFound,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseResolveVanityURL([]byte(tt.body))
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("parseResolveVanityURL() error = %v, want %v", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseResolveVanityURL() unexpected error: %v", err)
			}
			if got != tt.want {
				t.Errorf("parseResolveVanityURL() = %q, want %q", got, tt.want)
			}
		})
	}

	t.Run("malformed json", func(t *testing.T) {
		if _, err := parseResolveVanityURL([]byte(`{not json`)); err == nil {
			t.Fatal("parseResolveVanityURL() on malformed JSON returned no error")
		}
	})
}

func TestParsePlayerSummaries(t *testing.T) {
	t.Run("populated", func(t *testing.T) {
		body := `{"response":{"players":[{"steamid":"76561197960287930","personaname":"clbx","profileurl":"https://steamcommunity.com/id/clbx/","communityvisibilitystate":3}]}}`
		players, err := parsePlayerSummaries([]byte(body))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(players) != 1 {
			t.Fatalf("got %d players, want 1", len(players))
		}
		want := steamPlayer{
			SteamID:     "76561197960287930",
			PersonaName: "clbx",
			ProfileURL:  "https://steamcommunity.com/id/clbx/",
			Visibility:  3,
		}
		if players[0] != want {
			t.Errorf("player = %+v, want %+v", players[0], want)
		}
	})

	// An empty players array is the only signal that a raw SteamID64 doesn't
	// belong to any account.
	t.Run("empty players means no such account", func(t *testing.T) {
		players, err := parsePlayerSummaries([]byte(`{"response":{"players":[]}}`))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(players) != 0 {
			t.Fatalf("got %d players, want 0", len(players))
		}
	})

	t.Run("malformed json", func(t *testing.T) {
		if _, err := parsePlayerSummaries([]byte(`}`)); err == nil {
			t.Fatal("parsePlayerSummaries() on malformed JSON returned no error")
		}
	})
}

func TestParseOwnedGames(t *testing.T) {
	t.Run("normal library", func(t *testing.T) {
		body := `{"response":{"game_count":2,"games":[
			{"appid":548430,"name":"Deep Rock Galactic","playtime_forever":1234},
			{"appid":413150,"name":"Stardew Valley","playtime_forever":0}
		]}}`
		games, err := parseOwnedGames([]byte(body))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(games) != 2 {
			t.Fatalf("got %d games, want 2", len(games))
		}
		if games[0].AppID != 548430 || games[0].Name != "Deep Rock Galactic" || games[0].PlaytimeForever != 1234 {
			t.Errorf("games[0] = %+v", games[0])
		}
		if games[1].PlaytimeForever != 0 {
			t.Errorf("games[1] playtime = %d, want 0", games[1].PlaytimeForever)
		}
	})

	// This is the whole reason game_count is decoded as a pointer: a private
	// library and an empty one are otherwise identical.
	t.Run("private library", func(t *testing.T) {
		if _, err := parseOwnedGames([]byte(`{"response":{}}`)); !errors.Is(err, errLibraryPrivate) {
			t.Fatalf("parseOwnedGames() error = %v, want errLibraryPrivate", err)
		}
	})

	t.Run("empty library is not private", func(t *testing.T) {
		games, err := parseOwnedGames([]byte(`{"response":{"game_count":0}}`))
		if err != nil {
			t.Fatalf("parseOwnedGames() on an empty library returned error: %v", err)
		}
		if len(games) != 0 {
			t.Fatalf("got %d games, want 0", len(games))
		}
	})

	t.Run("nameless game gets a placeholder", func(t *testing.T) {
		games, err := parseOwnedGames([]byte(`{"response":{"game_count":1,"games":[{"appid":99,"playtime_forever":5}]}}`))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(games) != 1 || games[0].Name != "App 99" {
			t.Fatalf("games = %+v, want one game named \"App 99\"", games)
		}
	})

	t.Run("zero appid is skipped", func(t *testing.T) {
		games, err := parseOwnedGames([]byte(`{"response":{"game_count":1,"games":[{"appid":0,"name":"nope"}]}}`))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(games) != 0 {
			t.Fatalf("got %d games, want 0", len(games))
		}
	})

	t.Run("malformed json", func(t *testing.T) {
		if _, err := parseOwnedGames([]byte(`[`)); err == nil {
			t.Fatal("parseOwnedGames() on malformed JSON returned no error")
		}
	})
}

func TestRedactKey(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{
			in:   "https://api.steampowered.com/x/?key=DEADBEEF&steamid=1",
			want: "https://api.steampowered.com/x/?key=REDACTED&steamid=1",
		},
		{
			in:   "https://api.steampowered.com/x/?steamid=1&key=DEADBEEF",
			want: "https://api.steampowered.com/x/?steamid=1&key=REDACTED",
		},
		{
			in:   "https://api.steampowered.com/x/?steamid=1",
			want: "https://api.steampowered.com/x/?steamid=1",
		},
	}
	for _, tt := range tests {
		if got := redactKey(tt.in); got != tt.want {
			t.Errorf("redactKey(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
