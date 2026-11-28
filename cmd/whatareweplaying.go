package cmd

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"
	"github.com/clbx/juicebot/util"
)

const (
	// maxGroupSize bounds how many people one comparison will look up. A role
	// can resolve to hundreds of members, and that many library fetches is not
	// something a slash command should kick off, so an oversized group is
	// refused rather than quietly trimmed.
	maxGroupSize = 25

	// maxRoleMemberPages bounds the REST pagination in membersWithRole so a
	// very large guild can't spin.
	maxRoleMemberPages = 10

	// maxContentLen leaves headroom under Discord's 2000 character limit,
	// which counts differently from Go's len on multi-byte game names.
	maxContentLen = 1900
	maxRows       = 30

	gameNameWidth = 28
	timeColWidth  = 12
	dividerWidth  = 43

	// maxListedNames caps how many names an exclusion line spells out before
	// collapsing the rest into a count.
	maxListedNames = 6
)

// steamRegistrarID is the one Discord user allowed to register a Steam account
// on someone else's behalf. Everyone else can only register their own.
const steamRegistrarID = "72107400466804736"

// resolveRegisterTarget decides whose account a register call is for and
// whether the invoker may do it. Pure, so the authorization rule is unit
// tested rather than only exercised through a live interaction.
func resolveRegisterTarget(invokerID, requestedID string) (targetID string, onBehalf, allowed bool) {
	// Naming yourself explicitly is the same as omitting the option.
	if requestedID == "" || requestedID == invokerID {
		return invokerID, false, true
	}
	return requestedID, true, invokerID == steamRegistrarID
}

// missingMin and missingMax bound the "missing" option. MinValue is a *float64
// in discordgo, so it needs an addressable var.
var (
	missingMin    = 0.0
	missingMax    = 10.0
	accountMinLen = 2
)

var WhatArePlayingCommand = &discordgo.ApplicationCommand{
	Name:        "whatareweplaying",
	Description: "Find games everyone owns",
	Options: []*discordgo.ApplicationCommandOption{
		{
			Type:        discordgo.ApplicationCommandOptionSubCommand,
			Name:        "compare",
			Description: "Find games a group collectively owns",
			Options: []*discordgo.ApplicationCommandOption{
				{
					Type:        discordgo.ApplicationCommandOptionChannel,
					Name:        "channel",
					Description: "voice channel whose occupants to compare",
					Required:    false,
					ChannelTypes: []discordgo.ChannelType{
						discordgo.ChannelTypeGuildVoice,
						discordgo.ChannelTypeGuildStageVoice,
					},
				},
				{
					Type:        discordgo.ApplicationCommandOptionRole,
					Name:        "role",
					Description: "role whose members to compare",
					Required:    false,
				},
				// Discord has no multi-user option type, so individual people
				// are five separate optional options.
				{
					Type:        discordgo.ApplicationCommandOptionUser,
					Name:        "user1",
					Description: "additional player",
					Required:    false,
				},
				{
					Type:        discordgo.ApplicationCommandOptionUser,
					Name:        "user2",
					Description: "additional player",
					Required:    false,
				},
				{
					Type:        discordgo.ApplicationCommandOptionUser,
					Name:        "user3",
					Description: "additional player",
					Required:    false,
				},
				{
					Type:        discordgo.ApplicationCommandOptionUser,
					Name:        "user4",
					Description: "additional player",
					Required:    false,
				},
				{
					Type:        discordgo.ApplicationCommandOptionUser,
					Name:        "user5",
					Description: "additional player",
					Required:    false,
				},
				{
					Type:        discordgo.ApplicationCommandOptionInteger,
					Name:        "missing",
					Description: "allow games this many people don't own (0 = everyone)",
					Required:    false,
					MinValue:    &missingMin,
					MaxValue:    missingMax,
				},
				{
					Type:        discordgo.ApplicationCommandOptionBoolean,
					Name:        "refresh",
					Description: "re-pull libraries from Steam instead of using the cache",
					Required:    false,
				},
				{
					Type:        discordgo.ApplicationCommandOptionBoolean,
					Name:        "verbose",
					Description: "show group composition, cache age, and who was left out",
					Required:    false,
				},
			},
		},
		{
			Type:        discordgo.ApplicationCommandOptionSubCommand,
			Name:        "register",
			Description: "Link your Steam account",
			Options: []*discordgo.ApplicationCommandOption{
				{
					Type:        discordgo.ApplicationCommandOptionString,
					Name:        "account",
					Description: "SteamID64, vanity name, or profile URL",
					Required:    true,
					MinLength:   &accountMinLen,
					MaxLength:   200,
				},
				{
					Type:        discordgo.ApplicationCommandOptionUser,
					Name:        "user",
					Description: "register on someone else's behalf (restricted)",
					Required:    false,
				},
			},
		},
		{
			Type:        discordgo.ApplicationCommandOptionSubCommand,
			Name:        "unregister",
			Description: "Unlink your Steam account",
		},
		{
			Type:        discordgo.ApplicationCommandOptionSubCommand,
			Name:        "whoami",
			Description: "Show which Steam account is linked to you",
		},
	},
}

func WhatArePlayingAction(s *discordgo.Session, i *discordgo.InteractionCreate, config *util.JuiceBotConfig, db *sql.DB) {
	options := i.ApplicationCommandData().Options
	if len(options) == 0 {
		respond(s, i, "Pick a subcommand: compare, register, unregister, or whoami")
		return
	}

	subcommand := options[0]
	switch subcommand.Name {
	case "compare":
		handleWhatArePlayingCompare(s, i, config, db, subcommand.Options)
	case "register":
		handleSteamRegister(s, i, config, db, subcommand.Options)
	case "unregister":
		handleSteamUnregister(s, i, db)
	case "whoami":
		handleSteamWhoami(s, i, db)
	default:
		respond(s, i, "Pick a subcommand: compare, register, unregister, or whoami")
	}
}

// optionMap indexes options by name. Discord omits absent optional options from
// the slice entirely, so they can only be found by name, never by position.
func optionMap(options []*discordgo.ApplicationCommandInteractionDataOption) map[string]*discordgo.ApplicationCommandInteractionDataOption {
	byName := make(map[string]*discordgo.ApplicationCommandInteractionDataOption, len(options))
	for _, option := range options {
		byName[option.Name] = option
	}
	return byName
}

// interactionUserID returns the invoking user's ID from either a guild
// interaction (where Member is set) or a DM (where User is).
func interactionUserID(i *discordgo.InteractionCreate) string {
	if i.Member != nil && i.Member.User != nil {
		return i.Member.User.ID
	}
	if i.User != nil {
		return i.User.ID
	}
	return ""
}

// --- register / unregister / whoami -----------------------------------------

func handleSteamRegister(s *discordgo.Session, i *discordgo.InteractionCreate, config *util.JuiceBotConfig, db *sql.DB, options []*discordgo.ApplicationCommandInteractionDataOption) {
	discordID := interactionUserID(i)
	if discordID == "" {
		respond(s, i, "I couldn't tell who you are")
		return
	}
	client := sharedSteamClient()
	if !client.configured() {
		respond(s, i, "No Steam API key is configured, so Steam lookups are disabled")
		return
	}

	opts := optionMap(options)
	accountOpt, ok := opts["account"]
	if !ok {
		respond(s, i, "Give me a SteamID64, a vanity name, or a profile URL")
		return
	}
	raw := accountOpt.StringValue()

	// Work out whose account this is for before anything else, so an
	// unauthorized attempt costs no Steam calls.
	requestedID := ""
	if opt, ok := opts["user"]; ok {
		// Pass nil: UserValue makes a REST call per user otherwise.
		requestedID = opt.UserValue(nil).ID
	}
	targetID, onBehalf, allowed := resolveRegisterTarget(discordID, requestedID)
	if !allowed {
		respond(s, i, "You can only register your own Steam account")
		return
	}

	targetLabel := "you"
	if onBehalf {
		targetLabel = registerTargetLabel(i, targetID)
	}

	// Parse before deferring so bad input gets an immediate reply.
	if _, _, err := parseSteamAccountInput(raw); err != nil {
		respond(s, i, err.Error())
		return
	}

	if err := deferResponse(s, i); err != nil {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	player, err := client.resolveSteamAccount(ctx, raw)
	if err != nil {
		switch {
		case errors.Is(err, errSteamAccountNotFound):
			editResponse(s, i, fmt.Sprintf("I couldn't find a Steam account for %q", raw))
		case errors.Is(err, errNoSteamAPIKey):
			editResponse(s, i, "No Steam API key is configured, so Steam lookups are disabled")
		default:
			log.Printf("whatareweplaying: failed to resolve steam account %q: %v", raw, err)
			editResponse(s, i, "Steam didn't answer. Try again in a moment")
		}
		return
	}

	account := util.SteamAccount{
		DiscordID:   targetID,
		SteamID:     player.SteamID,
		PersonaName: player.PersonaName,
	}
	if err := util.UpsertSteamAccount(db, account); err != nil {
		log.Printf("whatareweplaying: failed to link steam account: %v", err)
		editResponse(s, i, "I couldn't save that link. Try again in a moment")
		return
	}

	label := player.PersonaName
	if label == "" {
		label = player.SteamID
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Linked %s to **%s** (`%s`).\n", targetLabel, label, player.SteamID)
	// Registering someone else means they never opted in, so the reply names
	// them and stays in-channel rather than ephemeral — they can see it
	// happened and undo it themselves.
	if onBehalf {
		fmt.Fprintf(&b, "<@%s> can run `/whatareweplaying unregister` to undo this. It lets anyone here see which games they own and how long they've played them.\n", targetID)
	} else {
		b.WriteString("Heads up: this lets anyone in the server run `/whatareweplaying compare` and see which games you own and how long you've played them. `/whatareweplaying unregister` undoes it.\n")
	}
	// Checking the library now means the privacy problem surfaces here rather
	// than silently dropping them from someone else's comparison later.
	if _, err := client.ownedGames(ctx, player.SteamID); errors.Is(err, errLibraryPrivate) {
		if onBehalf {
			fmt.Fprintf(&b, "\nOne thing: their game details are private, so I can't read the library yet. %s needs to set **Game details** to Public in their Steam privacy settings.", targetLabel)
		} else {
			b.WriteString("\nOne thing: your game details are private, so I can't read your library yet. Set **Game details** to Public in your Steam privacy settings.")
		}
	}
	editResponse(s, i, b.String())
}

// registerTargetLabel names the person being registered, using only data
// Discord already resolved so it costs no REST call.
func registerTargetLabel(i *discordgo.InteractionCreate, targetID string) string {
	if resolved := i.ApplicationCommandData().Resolved; resolved != nil {
		if member, ok := resolved.Members[targetID]; ok && member != nil && member.Nick != "" {
			return member.Nick
		}
		if user, ok := resolved.Users[targetID]; ok && user != nil && user.Username != "" {
			return user.Username
		}
	}
	return "user " + targetID
}

func handleSteamUnregister(s *discordgo.Session, i *discordgo.InteractionCreate, db *sql.DB) {
	discordID := interactionUserID(i)
	if discordID == "" {
		respond(s, i, "I couldn't tell who you are")
		return
	}

	deleted, err := util.DeleteSteamAccount(db, discordID)
	if err != nil {
		log.Printf("whatareweplaying: failed to unlink steam account: %v", err)
		respond(s, i, "I couldn't unlink that. Try again in a moment")
		return
	}
	if !deleted {
		respond(s, i, "You don't have a Steam account linked")
		return
	}
	respond(s, i, "Unlinked your Steam account. Your cached library stays until it expires.")
}

func handleSteamWhoami(s *discordgo.Session, i *discordgo.InteractionCreate, db *sql.DB) {
	discordID := interactionUserID(i)
	if discordID == "" {
		respond(s, i, "I couldn't tell who you are")
		return
	}

	account, err := util.GetSteamAccount(db, discordID)
	if err != nil {
		log.Printf("whatareweplaying: failed to look up steam account: %v", err)
		respond(s, i, "I couldn't look that up. Try again in a moment")
		return
	}
	if account == nil {
		respond(s, i, "You don't have a Steam account linked. Use `/whatareweplaying register` to add one.")
		return
	}

	label := account.PersonaName
	if label == "" {
		label = account.SteamID
	}
	respond(s, i, fmt.Sprintf("You're linked to **%s** (`%s`), since %s",
		label, account.SteamID, account.LinkedAt.Format("Jan 2, 2006")))
}

// --- group resolution -------------------------------------------------------

// groupSource records where a comparison's people came from, so the verbose
// footer can explain a group the invoker didn't spell out by hand.
type groupSource struct {
	ChannelName  string
	ChannelCount int
	RoleName     string
	RoleCount    int
	NamedCount   int
}

type resolvedGroup struct {
	IDs    []string
	Labels map[string]string
	Source groupSource
}

// resolveCompareGroup unions the channel, role and named-user options into one
// deduplicated set of Discord IDs. The second return value is a message to show
// the user instead of a result; empty means the group resolved fine.
func resolveCompareGroup(s *discordgo.Session, i *discordgo.InteractionCreate, opts map[string]*discordgo.ApplicationCommandInteractionDataOption) (*resolvedGroup, string) {
	data := i.ApplicationCommandData()
	group := &resolvedGroup{Labels: map[string]string{}}
	seen := map[string]bool{}

	add := func(id, label string) bool {
		if id == "" || seen[id] {
			return false
		}
		seen[id] = true
		group.IDs = append(group.IDs, id)
		if label != "" {
			group.Labels[id] = label
		}
		return true
	}

	if opt, ok := opts["channel"]; ok {
		// Pass nil: ChannelValue falls back to a REST call on a state miss,
		// and Resolved already carries everything we need.
		channelID := opt.ChannelValue(nil).ID
		name := channelID
		if data.Resolved != nil {
			if ch, ok := data.Resolved.Channels[channelID]; ok && ch != nil {
				if ch.Type != discordgo.ChannelTypeGuildVoice && ch.Type != discordgo.ChannelTypeGuildStageVoice {
					return nil, "That's not a voice channel"
				}
				if ch.Name != "" {
					name = ch.Name
				}
			}
		}

		occupants, err := voiceChannelOccupants(s, i.GuildID, channelID)
		if err != nil {
			log.Printf("whatareweplaying: voice state unavailable for guild %s: %v", i.GuildID, err)
			return nil, "I can't see voice channels yet — give me a moment and try again"
		}
		for _, id := range occupants {
			if add(id, guildMemberLabel(s, i.GuildID, id)) {
				group.Source.ChannelCount++
			}
		}
		group.Source.ChannelName = name
	}

	if opt, ok := opts["role"]; ok {
		// Pass nil and "" so this can't fall through to a REST GuildRoles call.
		roleID := opt.RoleValue(nil, "").ID
		name := roleID
		if data.Resolved != nil {
			if role, ok := data.Resolved.Roles[roleID]; ok && role != nil && role.Name != "" {
				name = role.Name
			}
		}
		// @everyone's role ID is the guild ID and no member lists it in their
		// own Roles, so scanning for it finds nobody and merely looks broken.
		if roleID == i.GuildID {
			return nil, "Pick a more specific role than @everyone"
		}

		members, err := membersWithRole(s, i.GuildID, roleID)
		if err != nil {
			log.Printf("whatareweplaying: failed to expand role %s in guild %s: %v", roleID, i.GuildID, err)
			return nil, "I couldn't read that role's members"
		}
		for _, member := range members {
			if member.User == nil {
				continue
			}
			if add(member.User.ID, memberLabel(member)) {
				group.Source.RoleCount++
			}
		}
		group.Source.RoleName = name
	}

	for _, name := range []string{"user1", "user2", "user3", "user4", "user5"} {
		opt, ok := opts[name]
		if !ok {
			continue
		}
		// Pass nil: UserValue makes a REST call per user otherwise.
		userID := opt.UserValue(nil).ID
		label := ""
		if data.Resolved != nil {
			if member, ok := data.Resolved.Members[userID]; ok && member != nil && member.Nick != "" {
				label = member.Nick
			} else if user, ok := data.Resolved.Users[userID]; ok && user != nil {
				label = user.Username
			}
		}
		if add(userID, label) {
			group.Source.NamedCount++
		}
	}

	if len(group.IDs) == 0 {
		if group.Source.ChannelName != "" || group.Source.RoleName != "" {
			return nil, "Nobody's there — that voice channel or role came back empty"
		}
		return nil, "Give me a voice channel, a role, some users, or any mix"
	}
	if len(group.IDs) > maxGroupSize {
		return nil, fmt.Sprintf("That resolves to %d people — narrow it down to %d or fewer", len(group.IDs), maxGroupSize)
	}

	return group, ""
}

// voiceChannelOccupants lists the users sitting in one voice channel. Voice
// state is gateway-only, so there is no REST fallback if the state cache is
// cold — that returns an error rather than an empty channel.
func voiceChannelOccupants(s *discordgo.Session, guildID, channelID string) ([]string, error) {
	guild, err := s.State.Guild(guildID)
	if err != nil {
		return nil, err
	}

	// State.Guild hands back the live guild with no copy and the voice state
	// handler mutates it under a write lock, so take a copy of the slice before
	// iterating. The lock must not be held across the State.Guild call above.
	s.State.RLock()
	states := make([]*discordgo.VoiceState, len(guild.VoiceStates))
	copy(states, guild.VoiceStates)
	s.State.RUnlock()

	var ids []string
	for _, state := range states {
		if state != nil && state.ChannelID == channelID {
			ids = append(ids, state.UserID)
		}
	}
	return ids, nil
}

// membersWithRole returns the non-bot members carrying a role. The state member
// cache is complete for small guilds but only holds a prefix of a large one's
// members, so this falls back to paginated REST when it looks short.
func membersWithRole(s *discordgo.Session, guildID, roleID string) ([]*discordgo.Member, error) {
	if guild, err := s.State.Guild(guildID); err == nil {
		s.State.RLock()
		complete := guild.MemberCount > 0 && len(guild.Members) >= guild.MemberCount
		var cached []*discordgo.Member
		if complete {
			cached = make([]*discordgo.Member, len(guild.Members))
			copy(cached, guild.Members)
		}
		s.State.RUnlock()
		if complete {
			return filterMembersByRole(cached, roleID), nil
		}
	}

	var matched []*discordgo.Member
	after := ""
	for page := 0; page < maxRoleMemberPages; page++ {
		batch, err := s.GuildMembers(guildID, after, 1000)
		if err != nil {
			return nil, err
		}
		if len(batch) == 0 {
			break
		}
		matched = append(matched, filterMembersByRole(batch, roleID)...)

		last := batch[len(batch)-1]
		if last == nil || last.User == nil {
			break
		}
		after = last.User.ID
		if len(batch) < 1000 {
			break
		}
	}
	return matched, nil
}

// filterMembersByRole keeps the members carrying roleID, dropping bots since
// they'll never have a Steam link and would only pad the excluded list.
func filterMembersByRole(members []*discordgo.Member, roleID string) []*discordgo.Member {
	var matched []*discordgo.Member
	for _, member := range members {
		if member == nil || member.User == nil || member.User.Bot {
			continue
		}
		for _, id := range member.Roles {
			if id == roleID {
				matched = append(matched, member)
				break
			}
		}
	}
	return matched
}

// memberLabel picks the best available display name for a member. discordgo
// v0.27.1 has no GlobalName or DisplayName, so this is nick then username.
func memberLabel(member *discordgo.Member) string {
	if member == nil {
		return ""
	}
	if member.Nick != "" {
		return member.Nick
	}
	if member.User != nil {
		return member.User.Username
	}
	return ""
}

// guildMemberLabel looks a member up in the state cache for a display name,
// accepting an empty result rather than making a REST call — the Steam persona
// name is the preferred label anyway.
func guildMemberLabel(s *discordgo.Session, guildID, userID string) string {
	member, err := s.State.Member(guildID, userID)
	if err != nil {
		return ""
	}
	return memberLabel(member)
}

// --- intersection -----------------------------------------------------------

// libraryMember is one participant whose library took part in the comparison.
type libraryMember struct {
	Label   string
	Tag     string
	SteamID string
	Games   map[int64]int // appid -> playtime in minutes
}

// candidate is one game the group collectively owns.
type candidate struct {
	AppID     int64
	Name      string
	Owners    []int // indices into the member slice, ascending
	GroupTime int   // playtime summed over Owners only, in minutes
}

// intersectLibraries returns every game owned by at least
// (len(members) - missing) of the group. Playtime is summed only over the
// members who actually own a game, so one nobody in the group has touched
// sorts to the top however many of them own it.
func intersectLibraries(members []libraryMember, names map[int64]string, missing int) []candidate {
	if len(members) == 0 {
		return nil
	}
	threshold := len(members) - missing
	if threshold < 1 {
		threshold = 1
	}

	nameFor := func(appID int64) string {
		if name, ok := names[appID]; ok && name != "" {
			return name
		}
		return fmt.Sprintf("App %d", appID)
	}

	// With nothing allowed to be missing, any appid absent from the smallest
	// library can't possibly reach a full owner count, so that library is the
	// cheapest possible seed.
	if threshold == len(members) {
		smallest := 0
		for idx := range members {
			if len(members[idx].Games) < len(members[smallest].Games) {
				smallest = idx
			}
		}

		var candidates []candidate
		for appID := range members[smallest].Games {
			owners := make([]int, 0, len(members))
			total := 0
			for idx := range members {
				minutes, owned := members[idx].Games[appID]
				if !owned {
					owners = nil
					break
				}
				owners = append(owners, idx)
				total += minutes
			}
			if owners == nil {
				continue
			}
			candidates = append(candidates, candidate{
				AppID:     appID,
				Name:      nameFor(appID),
				Owners:    owners,
				GroupTime: total,
			})
		}
		return candidates
	}

	// Otherwise it's a union, filtered by owner count at the end. Iterating
	// members in order keeps each Owners slice ascending and deterministic.
	byApp := make(map[int64]*candidate)
	for idx := range members {
		for appID, minutes := range members[idx].Games {
			entry, ok := byApp[appID]
			if !ok {
				entry = &candidate{AppID: appID, Name: nameFor(appID)}
				byApp[appID] = entry
			}
			entry.Owners = append(entry.Owners, idx)
			entry.GroupTime += minutes
		}
	}

	candidates := make([]candidate, 0, len(byApp))
	for _, entry := range byApp {
		if len(entry.Owners) >= threshold {
			candidates = append(candidates, *entry)
		}
	}
	return candidates
}

// orderCandidates sorts most-owners-first, then least-played-first within an
// owner count, then by name and appid so the table is stable run to run.
func orderCandidates(candidates []candidate) {
	sort.Slice(candidates, func(a, b int) bool {
		x, y := candidates[a], candidates[b]
		if len(x.Owners) != len(y.Owners) {
			return len(x.Owners) > len(y.Owners)
		}
		if x.GroupTime != y.GroupTime {
			return x.GroupTime < y.GroupTime
		}
		if x.Name != y.Name {
			return x.Name < y.Name
		}
		return x.AppID < y.AppID
	})
}

// --- rendering --------------------------------------------------------------

// compareResult is everything the renderer needs. It carries the exclusion
// lists on every run even though only a verbose render shows them, because a
// run can't know in advance whether it'll be asked for them.
type compareResult struct {
	Members          []libraryMember
	Candidates       []candidate
	Missing          int
	MissingGiven     bool
	RequestedMissing int
	MissingClamped   bool
	Unregistered     []string
	Private          []string
	Failed           []string
	OldestCache      time.Time
	CacheKnown       bool
	FetchedLive      bool
	Source           groupSource
	Verbose          bool
	Now              time.Time
}

// formatGroupTime renders a group's combined playtime. Zero reads as "never",
// which is the headline case for a least-played-first list.
func formatGroupTime(minutes int) string {
	if minutes <= 0 {
		return "never"
	}
	return formatTurnDuration(time.Duration(minutes) * time.Minute)
}

// truncateRunes shortens a string to a rune count. The existing byte-based
// truncate would cut Steam titles mid-rune, since they carry trademark signs,
// em-dashes and CJK where the repo's player names never did.
func truncateRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	runes := []rune(s)
	if max <= 1 {
		return string(runes[:max])
	}
	return string(runes[:max-1]) + "…"
}

// padRunes left-aligns to a rune width, so multi-byte game names don't shift
// the columns the way %-28s on bytes would.
func padRunes(s string, width int) string {
	if n := width - utf8.RuneCountInString(s); n > 0 {
		return s + strings.Repeat(" ", n)
	}
	return s
}

func sectionDivider(label string) string {
	prefix := "── " + label + " "
	if n := dividerWidth - utf8.RuneCountInString(prefix); n > 0 {
		prefix += strings.Repeat("─", n)
	}
	return prefix
}

func columnHeader(withMissing bool) string {
	header := padRunes("#", 3) + padRunes("Game", gameNameWidth) + padRunes("Group time", timeColWidth)
	if withMissing {
		header += "No"
	}
	return strings.TrimRight(header, " ")
}

func candidateRow(position int, c candidate, members []libraryMember, withMissing bool) string {
	row := padRunes(fmt.Sprintf("%d", position), 3) +
		padRunes(truncateRunes(c.Name, gameNameWidth-1), gameNameWidth) +
		padRunes(formatGroupTime(c.GroupTime), timeColWidth)
	if withMissing {
		row += missingTags(c, members)
	}
	return strings.TrimRight(row, " ")
}

// missingTags lists the one-letter tags of the members who don't own a game.
func missingTags(c candidate, members []libraryMember) string {
	owners := make(map[int]bool, len(c.Owners))
	for _, idx := range c.Owners {
		owners[idx] = true
	}
	var tags []string
	for idx := range members {
		if !owners[idx] {
			tags = append(tags, members[idx].Tag)
		}
	}
	return strings.Join(tags, ",")
}

// memberTag assigns the short labels used by the missing column: A-Z, then
// numbers if a group somehow runs past the alphabet.
func memberTag(index int) string {
	if index < 26 {
		return string(rune('A' + index))
	}
	return fmt.Sprintf("%d", index+1)
}

// joinNames spells out a capped number of names, collapsing the rest.
func joinNames(names []string) string {
	if len(names) <= maxListedNames {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s +%d more", strings.Join(names[:maxListedNames], ", "), len(names)-maxListedNames)
}

func describeSource(source groupSource, usable int) string {
	var parts []string
	if source.ChannelName != "" {
		parts = append(parts, fmt.Sprintf("#%s (%d)", source.ChannelName, source.ChannelCount))
	}
	if source.RoleName != "" {
		parts = append(parts, fmt.Sprintf("@%s (%d)", source.RoleName, source.RoleCount))
	}
	if source.NamedCount > 0 {
		parts = append(parts, fmt.Sprintf("%d named", source.NamedCount))
	}
	if len(parts) == 0 {
		return ""
	}
	return fmt.Sprintf("Group: %s · %d with linked libraries", strings.Join(parts, " + "), usable)
}

// buildFooter assembles the verbose-only diagnostics block. Each line is
// independently conditional, so promoting one out of verbose later is a
// one-line change.
func buildFooter(res compareResult, shown, matched int) string {
	var lines []string

	if source := describeSource(res.Source, len(res.Members)); source != "" {
		lines = append(lines, source)
	}

	sorted := fmt.Sprintf("Sorted least-played first · %d matched", matched)
	if shown < matched {
		sorted = fmt.Sprintf("Sorted least-played first · %d matched, showing %d", matched, shown)
	}
	lines = append(lines, sorted)

	switch {
	case res.FetchedLive:
		lines = append(lines, "Libraries just pulled from Steam")
	case res.CacheKnown:
		age := res.Now.Sub(res.OldestCache)
		if age < time.Minute {
			lines = append(lines, "Libraries just pulled from Steam")
		} else {
			lines = append(lines, fmt.Sprintf("Libraries cached %s ago · add refresh:true to re-pull", formatTurnDuration(age)))
		}
	}

	if len(res.Unregistered) > 0 {
		lines = append(lines, "Not registered: "+joinNames(res.Unregistered))
	}
	if len(res.Private) > 0 {
		lines = append(lines, "Private library: "+joinNames(res.Private)+" (set Game details to Public)")
	}
	if len(res.Failed) > 0 {
		lines = append(lines, "Steam lookup failed: "+joinNames(res.Failed))
	}

	if len(lines) == 0 {
		return ""
	}
	return "\n" + strings.Join(lines, "\n") + "\n"
}

// renderWhatArePlaying formats a finished comparison.
//
// There are two layouts. Without a missing count every candidate is owned by
// everyone, so ownership sections, the missing column and the tag legend would
// all be dead weight and the list is flat. With one, candidates are grouped by
// owner count and the missing column names who to wait for.
func renderWhatArePlaying(res compareResult) string {
	groupSize := len(res.Members)

	header := fmt.Sprintf("What Are We Playing — %d players", groupSize)
	if res.MissingClamped {
		// This answers what the user typed, so it stays visible regardless of
		// the verbose flag.
		header += fmt.Sprintf(" · missing capped at %d", res.Missing)
	}

	// The footer length has to be reserved before rows are laid out, so it's
	// built with the largest counts it could print; the real one is never
	// longer.
	reservedFooter := ""
	if res.Verbose {
		reservedFooter = buildFooter(res, len(res.Candidates), len(res.Candidates))
	}

	const fence = "```"
	var body strings.Builder
	budget := maxContentLen - len(fence+"\n") - len("\n"+fence) - len(reservedFooter)

	rows := 0
	addLine := func(line string) bool {
		if body.Len()+len(line)+1 > budget {
			return false
		}
		body.WriteString(line)
		body.WriteString("\n")
		return true
	}

	addLine(header)
	addLine(strings.Repeat("━", dividerWidth))

	if res.MissingGiven {
		// The legend only appears here, because only this layout's missing
		// column refers to the tags.
		var legend []string
		for idx := range res.Members {
			legend = append(legend, fmt.Sprintf("%s %s", res.Members[idx].Tag, res.Members[idx].Label))
		}
		addLine("")
		addLine(truncateRunes(strings.Join(legend, "   "), 200))

		lowest := groupSize - res.Missing
		if lowest < 1 {
			lowest = 1
		}
	sections:
		for count := groupSize; count >= lowest; count-- {
			var section []candidate
			for _, c := range res.Candidates {
				if len(c.Owners) == count {
					section = append(section, c)
				}
			}
			if len(section) == 0 {
				continue
			}

			label := fmt.Sprintf("%d of %d", count, groupSize)
			if count == groupSize {
				label = fmt.Sprintf("Everyone owns it (%d/%d)", groupSize, groupSize)
			}
			// A section header with no room for a row beneath it is worse than
			// no section, so both go in together.
			withMissing := count < groupSize
			if body.Len()+len(sectionDivider(label))+len(columnHeader(withMissing))+len(candidateRow(1, section[0], res.Members, withMissing))+4 > budget {
				break sections
			}
			addLine("")
			addLine(sectionDivider(label))
			addLine(columnHeader(withMissing))

			for position, c := range section {
				if rows >= maxRows {
					break sections
				}
				if !addLine(candidateRow(position+1, c, res.Members, withMissing)) {
					break sections
				}
				rows++
			}
		}
	} else {
		addLine(columnHeader(false))
		for position, c := range res.Candidates {
			if rows >= maxRows {
				break
			}
			if !addLine(candidateRow(position+1, c, res.Members, false)) {
				break
			}
			rows++
		}
	}

	var out strings.Builder
	out.WriteString(fence)
	out.WriteString("\n")
	out.WriteString(body.String())
	if res.Verbose {
		out.WriteString(buildFooter(res, rows, len(res.Candidates)))
	}
	// The closing fence is unconditional: dropping it on a truncated message
	// leaves an unterminated code block that swallows everything after it.
	out.WriteString(fence)
	return out.String()
}

// --- compare ----------------------------------------------------------------

func handleWhatArePlayingCompare(s *discordgo.Session, i *discordgo.InteractionCreate, config *util.JuiceBotConfig, db *sql.DB, options []*discordgo.ApplicationCommandInteractionDataOption) {
	if i.GuildID == "" {
		respond(s, i, "Run this in a server — I need a voice channel or role to look at")
		return
	}
	if !sharedSteamClient().configured() {
		respond(s, i, "No Steam API key is configured, so Steam lookups are disabled")
		return
	}

	opts := optionMap(options)

	// Whether missing was given decides the layout, and that's distinct from
	// its value: missing:0 means the same thing to the algorithm as leaving it
	// out, but asks for the sectioned table.
	missing, missingGiven := 0, false
	if opt, ok := opts["missing"]; ok {
		missing, missingGiven = int(opt.IntValue()), true
	}
	refresh := false
	if opt, ok := opts["refresh"]; ok {
		refresh = opt.BoolValue()
	}
	verbose := false
	if opt, ok := opts["verbose"]; ok {
		verbose = opt.BoolValue()
	}

	// Resolve the group before deferring so a bad request answers immediately.
	group, message := resolveCompareGroup(s, i, opts)
	if message != "" {
		respond(s, i, message)
		return
	}

	if err := deferResponse(s, i); err != nil {
		return
	}

	// This handler already runs in its own goroutine — discordgo dispatches
	// every event with `go` unless SyncEvents is set — so the Steam work can
	// block here without stalling the gateway.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	editResponse(s, i, runCompare(ctx, config, db, group, missing, missingGiven, refresh, verbose))
}

// runCompare does the whole comparison and returns the message to show. It
// never returns an empty string, because every path out of a deferred
// interaction has to replace the "thinking" placeholder with something.
func runCompare(ctx context.Context, config *util.JuiceBotConfig, db *sql.DB, group *resolvedGroup, missing int, missingGiven, refresh, verbose bool) (out string) {
	// An unrecovered panic in a go-dispatched handler takes down the process,
	// and it would also leave the placeholder hanging.
	defer func() {
		if r := recover(); r != nil {
			log.Printf("whatareweplaying: compare panicked: %v", r)
			out = "Something went wrong building that comparison"
		}
	}()

	accounts, err := util.GetSteamAccounts(db, group.IDs)
	if err != nil {
		log.Printf("whatareweplaying: failed to load steam accounts: %v", err)
		return "I couldn't look up who's registered. Try again in a moment"
	}

	linked := make(map[string]util.SteamAccount, len(accounts))
	for _, account := range accounts {
		linked[account.DiscordID] = account
	}

	// Walk group.IDs rather than the accounts slice so both the registered and
	// unregistered lists come out in a stable, caller-defined order.
	var unregistered []string
	var wanted []util.SteamAccount
	seenSteamIDs := map[string]bool{}
	for _, discordID := range group.IDs {
		account, ok := linked[discordID]
		if !ok {
			unregistered = append(unregistered, displayName(group, discordID))
			continue
		}
		// Two Discord accounts can link the same Steam account; counting it
		// twice would corrupt both the owner counts and the playtime sums.
		if seenSteamIDs[account.SteamID] {
			continue
		}
		seenSteamIDs[account.SteamID] = true
		wanted = append(wanted, account)
	}

	if len(wanted) == 0 {
		return "Nobody in that group has a Steam account linked. `/whatareweplaying register` fixes that."
	}

	client := sharedSteamClient()
	ttl := libraryTTL(config)

	type fetchResult struct {
		games       []util.OwnedGame
		refreshedAt time.Time
		live        bool
		err         error
	}
	results := make([]fetchResult, len(wanted))

	// Bounded concurrency: there's no Steam rate limit to respect here, this
	// just avoids opening a socket per person all at once. Results go into
	// preallocated slots so no goroutine shares a map.
	var wg sync.WaitGroup
	semaphore := make(chan struct{}, steamFetchConcurrency)
	for idx := range wanted {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			semaphore <- struct{}{}
			defer func() { <-semaphore }()

			games, refreshedAt, live, err := libraryFor(ctx, client, db, wanted[idx].SteamID, ttl, refresh)
			results[idx] = fetchResult{games: games, refreshedAt: refreshedAt, live: live, err: err}
		}(idx)
	}
	wg.Wait()

	var members []libraryMember
	var private, failed []string
	names := map[int64]string{}
	oldestCache := time.Time{}
	cacheKnown := false
	fetchedLive := false

	for idx, account := range wanted {
		result := results[idx]
		label := accountLabel(group, account)

		if result.err != nil {
			if errors.Is(result.err, errLibraryPrivate) {
				private = append(private, label)
			} else {
				log.Printf("whatareweplaying: failed to load library for %s: %v", account.SteamID, result.err)
				failed = append(failed, label)
			}
			continue
		}

		games := make(map[int64]int, len(result.games))
		for _, game := range result.games {
			// A library can list an appid twice; keep the larger playtime.
			if existing, ok := games[game.AppID]; !ok || game.PlaytimeForever > existing {
				games[game.AppID] = game.PlaytimeForever
			}
			if _, ok := names[game.AppID]; !ok {
				names[game.AppID] = game.Name
			}
		}

		if result.live {
			fetchedLive = true
		}
		if !result.refreshedAt.IsZero() && (!cacheKnown || result.refreshedAt.Before(oldestCache)) {
			oldestCache = result.refreshedAt
			cacheKnown = true
		}

		members = append(members, libraryMember{
			Label:   label,
			Tag:     memberTag(len(members)),
			SteamID: account.SteamID,
			Games:   games,
		})
	}

	if len(members) < 2 {
		var b strings.Builder
		b.WriteString("I need at least two people with linked, public libraries to compare.")
		// These would normally be verbose-only, but with no table to show they
		// are the entire answer.
		if len(unregistered) > 0 {
			fmt.Fprintf(&b, "\nNot registered: %s", joinNames(unregistered))
		}
		if len(private) > 0 {
			fmt.Fprintf(&b, "\nPrivate library: %s (set Game details to Public)", joinNames(private))
		}
		if len(failed) > 0 {
			fmt.Fprintf(&b, "\nSteam lookup failed: %s", joinNames(failed))
		}
		return b.String()
	}

	// The option's MaxValue can't know the group size, and a missing count at
	// or past it would set the threshold to zero and match everything anyone
	// owns, so clamp and say so.
	requested := missing
	if missing > len(members)-1 {
		missing = len(members) - 1
	}
	if missing < 0 {
		missing = 0
	}

	candidates := intersectLibraries(members, names, missing)
	orderCandidates(candidates)

	if len(candidates) == 0 {
		if missing == 0 {
			return fmt.Sprintf("Those %d libraries have nothing in common. Try `missing:1`.", len(members))
		}
		return fmt.Sprintf("Nothing is owned by at least %d of those %d people.", len(members)-missing, len(members))
	}

	return renderWhatArePlaying(compareResult{
		Members:          members,
		Candidates:       candidates,
		Missing:          missing,
		MissingGiven:     missingGiven,
		RequestedMissing: requested,
		MissingClamped:   requested != missing,
		Unregistered:     unregistered,
		Private:          private,
		Failed:           failed,
		OldestCache:      oldestCache,
		CacheKnown:       cacheKnown,
		FetchedLive:      fetchedLive,
		Source:           group.Source,
		Verbose:          verbose,
		Now:              time.Now(),
	})
}

// displayName labels a Discord user who has no Steam link to borrow a name
// from, falling back to a mention-proof ID.
func displayName(group *resolvedGroup, discordID string) string {
	if label, ok := group.Labels[discordID]; ok && label != "" {
		return label
	}
	return "user " + discordID
}

// accountLabel prefers the Steam persona name — it's the identity that owns the
// games being listed — then falls back to the Discord side.
func accountLabel(group *resolvedGroup, account util.SteamAccount) string {
	if account.PersonaName != "" {
		return account.PersonaName
	}
	return displayName(group, account.DiscordID)
}
