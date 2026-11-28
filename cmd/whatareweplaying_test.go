package cmd

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// testMembers builds members from per-person appid->minutes maps, tagging them
// the same way the real resolution does.
func testMembers(libraries ...map[int64]int) []libraryMember {
	members := make([]libraryMember, 0, len(libraries))
	for idx, games := range libraries {
		members = append(members, libraryMember{
			Label:   fmt.Sprintf("player%d", idx+1),
			Tag:     memberTag(idx),
			SteamID: fmt.Sprintf("7656119795000000%02d", idx),
			Games:   games,
		})
	}
	return members
}

func testNames(appIDs ...int64) map[int64]string {
	names := map[int64]string{}
	for _, appID := range appIDs {
		names[appID] = fmt.Sprintf("Game %d", appID)
	}
	return names
}

// candidateByAppID finds a candidate so assertions don't depend on sort order.
func candidateByAppID(candidates []candidate, appID int64) (candidate, bool) {
	for _, c := range candidates {
		if c.AppID == appID {
			return c, true
		}
	}
	return candidate{}, false
}

func TestIntersectLibrariesEveryoneOwns(t *testing.T) {
	members := testMembers(
		map[int64]int{1: 10, 2: 0, 3: 5},
		map[int64]int{1: 20, 2: 0},
		map[int64]int{1: 0, 2: 0, 4: 99},
	)

	candidates := intersectLibraries(members, testNames(1, 2, 3, 4), 0)
	if len(candidates) != 2 {
		t.Fatalf("got %d candidates, want 2 (appids 1 and 2)", len(candidates))
	}

	one, ok := candidateByAppID(candidates, 1)
	if !ok {
		t.Fatal("appid 1 is owned by everyone but is missing")
	}
	if len(one.Owners) != 3 {
		t.Errorf("appid 1 owners = %v, want all three", one.Owners)
	}
	if one.GroupTime != 30 {
		t.Errorf("appid 1 group time = %d, want 30", one.GroupTime)
	}
	if one.Name != "Game 1" {
		t.Errorf("appid 1 name = %q, want %q", one.Name, "Game 1")
	}

	if _, ok := candidateByAppID(candidates, 3); ok {
		t.Error("appid 3 is owned by one person and should not be a candidate")
	}
}

func TestIntersectLibrariesNoOverlap(t *testing.T) {
	members := testMembers(
		map[int64]int{1: 10},
		map[int64]int{2: 10},
	)
	if candidates := intersectLibraries(members, testNames(1, 2), 0); len(candidates) != 0 {
		t.Fatalf("got %d candidates for disjoint libraries, want 0", len(candidates))
	}
}

func TestIntersectLibrariesMissingOne(t *testing.T) {
	members := testMembers(
		map[int64]int{1: 10, 2: 7},
		map[int64]int{1: 20, 2: 3},
		map[int64]int{1: 0, 3: 4},
	)

	candidates := intersectLibraries(members, testNames(1, 2, 3), 1)

	one, ok := candidateByAppID(candidates, 1)
	if !ok || len(one.Owners) != 3 {
		t.Fatalf("appid 1 should still be a 3-owner candidate, got %+v", one)
	}
	two, ok := candidateByAppID(candidates, 2)
	if !ok {
		t.Fatal("appid 2 is owned by 2 of 3 and should match at missing=1")
	}
	if len(two.Owners) != 2 {
		t.Errorf("appid 2 owners = %v, want player1 and player2", two.Owners)
	}
	if two.GroupTime != 10 {
		t.Errorf("appid 2 group time = %d, want 10 (7+3, owners only)", two.GroupTime)
	}
	// Owned by one of three, so it needs missing=2, not missing=1.
	if _, ok := candidateByAppID(candidates, 3); ok {
		t.Error("appid 3 is owned by 1 of 3 and should not match at missing=1")
	}
}

// Playtime must only count the people who actually own a game, otherwise a
// game one person has sunk 100 hours into would outrank a game nobody has
// touched purely because of who else is in the room.
func TestIntersectLibrariesPlaytimeCountsOwnersOnly(t *testing.T) {
	members := testMembers(
		map[int64]int{1: 600, 2: 0},
		map[int64]int{2: 0},
		map[int64]int{2: 0},
	)

	candidates := intersectLibraries(members, testNames(1, 2), 2)

	one, ok := candidateByAppID(candidates, 1)
	if !ok {
		t.Fatal("appid 1 missing")
	}
	if one.GroupTime != 600 {
		t.Errorf("appid 1 group time = %d, want 600", one.GroupTime)
	}
	two, ok := candidateByAppID(candidates, 2)
	if !ok {
		t.Fatal("appid 2 missing")
	}
	if two.GroupTime != 0 {
		t.Errorf("appid 2 group time = %d, want 0", two.GroupTime)
	}
}

// A missing count at or past the group size would drop the threshold to zero
// and admit every game anyone owns. The caller clamps, but the function must
// not blow past a threshold of 1 even if handed a silly value.
func TestIntersectLibrariesThresholdNeverGoesBelowOne(t *testing.T) {
	members := testMembers(
		map[int64]int{1: 1},
		map[int64]int{2: 1},
	)
	candidates := intersectLibraries(members, testNames(1, 2), 99)
	if len(candidates) != 2 {
		t.Fatalf("got %d candidates, want both games at a floored threshold", len(candidates))
	}
	for _, c := range candidates {
		if len(c.Owners) != 1 {
			t.Errorf("appid %d owners = %v, want exactly one", c.AppID, c.Owners)
		}
	}
}

func TestIntersectLibrariesOwnersAreAscending(t *testing.T) {
	members := testMembers(
		map[int64]int{1: 1},
		map[int64]int{1: 1},
		map[int64]int{1: 1},
	)
	for _, missing := range []int{0, 1} {
		candidates := intersectLibraries(members, testNames(1), missing)
		if len(candidates) != 1 {
			t.Fatalf("missing=%d: got %d candidates, want 1", missing, len(candidates))
		}
		owners := candidates[0].Owners
		for idx := 1; idx < len(owners); idx++ {
			if owners[idx-1] >= owners[idx] {
				t.Fatalf("missing=%d: owners %v are not ascending", missing, owners)
			}
		}
	}
}

func TestOrderCandidates(t *testing.T) {
	candidates := []candidate{
		{AppID: 10, Name: "Zebra", Owners: []int{0, 1}, GroupTime: 0},
		{AppID: 11, Name: "Alpha", Owners: []int{0, 1, 2}, GroupTime: 500},
		{AppID: 12, Name: "Beta", Owners: []int{0, 1, 2}, GroupTime: 0},
		{AppID: 13, Name: "Beta", Owners: []int{0, 1, 2}, GroupTime: 0},
	}
	orderCandidates(candidates)

	gotOrder := make([]int64, 0, len(candidates))
	for _, c := range candidates {
		gotOrder = append(gotOrder, c.AppID)
	}
	// Owner count dominates, then least-played, then name, then appid.
	wantOrder := []int64{12, 13, 11, 10}
	for idx := range wantOrder {
		if gotOrder[idx] != wantOrder[idx] {
			t.Fatalf("order = %v, want %v", gotOrder, wantOrder)
		}
	}
}

func TestFormatGroupTime(t *testing.T) {
	tests := []struct {
		minutes int
		want    string
	}{
		{minutes: 0, want: "never"},
		{minutes: -5, want: "never"},
		{minutes: 1, want: "1m"},
		{minutes: 59, want: "59m"},
		{minutes: 60, want: "1h"},
		{minutes: 64, want: "1h 4m"},
		{minutes: 750, want: "12h 30m"},
	}
	for _, tt := range tests {
		if got := formatGroupTime(tt.minutes); got != tt.want {
			t.Errorf("formatGroupTime(%d) = %q, want %q", tt.minutes, got, tt.want)
		}
	}
}

func TestTruncateRunes(t *testing.T) {
	tests := []struct {
		in   string
		max  int
		want string
	}{
		{in: "short", max: 10, want: "short"},
		{in: "exactly-10", max: 10, want: "exactly-10"},
		{in: "abcdefghijk", max: 10, want: "abcdefghi…"},
		// Byte-based truncation would cut these mid-rune and emit U+FFFD.
		{in: "日本語のゲーム", max: 4, want: "日本語…"},
		{in: "Café™ Deluxe", max: 6, want: "Café™…"},
	}
	for _, tt := range tests {
		got := truncateRunes(tt.in, tt.max)
		if got != tt.want {
			t.Errorf("truncateRunes(%q, %d) = %q, want %q", tt.in, tt.max, got, tt.want)
		}
		if n := len([]rune(got)); n > tt.max {
			t.Errorf("truncateRunes(%q, %d) returned %d runes, over the max", tt.in, tt.max, n)
		}
	}
}

func TestJoinNames(t *testing.T) {
	short := []string{"a", "b"}
	if got := joinNames(short); got != "a, b" {
		t.Errorf("joinNames(%v) = %q", short, got)
	}

	long := []string{"a", "b", "c", "d", "e", "f", "g", "h"}
	got := joinNames(long)
	if !strings.HasSuffix(got, "+2 more") {
		t.Errorf("joinNames(%v) = %q, want a +2 more suffix", long, got)
	}
	if strings.Contains(got, "g") {
		t.Errorf("joinNames(%v) = %q, should have stopped at %d names", long, got, maxListedNames)
	}
}

func TestMemberTag(t *testing.T) {
	if got := memberTag(0); got != "A" {
		t.Errorf("memberTag(0) = %q, want A", got)
	}
	if got := memberTag(25); got != "Z" {
		t.Errorf("memberTag(25) = %q, want Z", got)
	}
	// Past the alphabet it has to stay a short, unique label.
	if got := memberTag(26); got != "27" {
		t.Errorf("memberTag(26) = %q, want 27", got)
	}
}

// --- rendering --------------------------------------------------------------

// baseResult is a small, valid comparison to vary one field at a time from.
func baseResult() compareResult {
	members := testMembers(
		map[int64]int{1: 0, 2: 190},
		map[int64]int{1: 0, 2: 390},
		map[int64]int{1: 0},
	)
	names := testNames(1, 2)
	candidates := intersectLibraries(members, names, 1)
	orderCandidates(candidates)

	return compareResult{
		Members:      members,
		Candidates:   candidates,
		Missing:      1,
		MissingGiven: true,
		OldestCache:  time.Date(2026, 11, 6, 9, 0, 0, 0, time.UTC),
		CacheKnown:   true,
		Source: groupSource{
			ChannelName:  "game-night",
			ChannelCount: 3,
		},
		Now: time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC),
	}
}

// assertFenced checks the invariants that hold for every render: it fits in a
// Discord message and the code block is closed.
func assertFenced(t *testing.T, out string) {
	t.Helper()
	if len(out) > maxContentLen {
		t.Errorf("output is %d bytes, over the %d budget", len(out), maxContentLen)
	}
	if !strings.HasPrefix(out, "```\n") {
		t.Errorf("output does not open with a code fence: %q", out[:min(20, len(out))])
	}
	if !strings.HasSuffix(out, "```") {
		t.Error("output does not end with a closing code fence")
	}
	// An unterminated block would swallow every message after it.
	if n := strings.Count(out, "```"); n != 2 {
		t.Errorf("found %d code fences, want exactly 2", n)
	}
}

func TestRenderDefaultLayoutIsFlat(t *testing.T) {
	res := baseResult()
	res.Missing = 0
	res.MissingGiven = false
	res.Candidates = intersectLibraries(res.Members, testNames(1, 2), 0)
	orderCandidates(res.Candidates)

	out := renderWhatArePlaying(res)
	assertFenced(t, out)

	if strings.Contains(out, "──") {
		t.Error("default layout should have no ownership section headers")
	}
	if strings.Contains(out, "Everyone owns it") {
		t.Error("default layout should have no section labels")
	}
	// The tag legend is only meaningful alongside a missing column.
	if strings.Contains(out, "A player1") {
		t.Error("default layout should have no member tag legend")
	}
	if strings.Contains(strings.SplitN(out, "\n", 4)[2], "No") {
		t.Errorf("default layout column header should have no No column: %q", out)
	}
	if !strings.Contains(out, "Game 1") {
		t.Errorf("default layout is missing the one game everyone owns:\n%s", out)
	}
	// Only appid 1 is owned by all three.
	if strings.Contains(out, "Game 2") {
		t.Error("default layout should only list games everyone owns")
	}
}

func TestRenderSectionedLayoutWhenMissingGiven(t *testing.T) {
	out := renderWhatArePlaying(baseResult())
	assertFenced(t, out)

	if !strings.Contains(out, "Everyone owns it (3/3)") {
		t.Errorf("missing a full-group section header:\n%s", out)
	}
	if !strings.Contains(out, "2 of 3") {
		t.Errorf("missing a relaxed section header:\n%s", out)
	}
	if !strings.Contains(out, "A player1") {
		t.Errorf("sectioned layout should carry the tag legend:\n%s", out)
	}
	// Player 3 doesn't own appid 2, so the relaxed row names them.
	if !strings.Contains(out, "Game 2") {
		t.Errorf("missing the all-but-one game:\n%s", out)
	}
	lines := strings.Split(out, "\n")
	var noColumnHeaders int
	for _, line := range lines {
		if strings.HasSuffix(line, "No") {
			noColumnHeaders++
		}
	}
	// Only the relaxed section gets a No column; the full-group one's would
	// always be empty.
	if noColumnHeaders != 1 {
		t.Errorf("found %d No column headers, want 1:\n%s", noColumnHeaders, out)
	}
	if !strings.Contains(out, "C") {
		t.Errorf("relaxed row should tag the person missing the game:\n%s", out)
	}
}

func TestRenderEmptySectionsAreSkipped(t *testing.T) {
	// Everyone owns appid 1 and nobody is short of anything else, so the
	// "2 of 3" section has nothing to show.
	members := testMembers(
		map[int64]int{1: 0},
		map[int64]int{1: 0},
		map[int64]int{1: 0},
	)
	candidates := intersectLibraries(members, testNames(1), 1)
	orderCandidates(candidates)

	res := baseResult()
	res.Members = members
	res.Candidates = candidates

	out := renderWhatArePlaying(res)
	assertFenced(t, out)
	if strings.Contains(out, "2 of 3") {
		t.Errorf("an empty section header was printed:\n%s", out)
	}
}

func TestRenderNoFooterWithoutVerbose(t *testing.T) {
	res := baseResult()
	res.Verbose = false
	res.Unregistered = []string{"eve", "frank"}
	res.Private = []string{"grace"}

	out := renderWhatArePlaying(res)
	assertFenced(t, out)

	for _, forbidden := range []string{"Sorted least-played first", "Not registered", "Private library", "Group:", "cached"} {
		if strings.Contains(out, forbidden) {
			t.Errorf("non-verbose output leaked footer text %q:\n%s", forbidden, out)
		}
	}
}

func TestRenderFooterWithVerbose(t *testing.T) {
	res := baseResult()
	res.Verbose = true
	res.Unregistered = []string{"eve", "frank"}
	res.Private = []string{"grace"}

	out := renderWhatArePlaying(res)
	assertFenced(t, out)

	for _, want := range []string{
		"Group: #game-night (3)",
		"Sorted least-played first",
		"Libraries cached 3h ago",
		"Not registered: eve, frank",
		"Private library: grace (set Game details to Public)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("verbose output missing %q:\n%s", want, out)
		}
	}
}

// The clamp notice answers what the user typed, so it must show up with or
// without verbose.
func TestRenderClampNoticeIsNotGatedByVerbose(t *testing.T) {
	for _, verbose := range []bool{false, true} {
		res := baseResult()
		res.Verbose = verbose
		res.MissingClamped = true
		res.RequestedMissing = 9
		res.Missing = 2

		out := renderWhatArePlaying(res)
		assertFenced(t, out)
		if !strings.Contains(out, "missing capped at 2") {
			t.Errorf("verbose=%v: clamp notice missing:\n%s", verbose, out)
		}
	}
}

// Without category filtering the candidate list is long, so truncation is the
// normal path rather than an edge case.
func TestRenderTruncatesLargeResults(t *testing.T) {
	libraryA := map[int64]int{}
	libraryB := map[int64]int{}
	names := map[int64]string{}
	for appID := int64(1); appID <= 400; appID++ {
		libraryA[appID] = int(appID)
		libraryB[appID] = int(appID)
		names[appID] = fmt.Sprintf("A Rather Long Game Title %d", appID)
	}
	members := testMembers(libraryA, libraryB)
	candidates := intersectLibraries(members, names, 0)
	orderCandidates(candidates)

	for _, verbose := range []bool{false, true} {
		res := compareResult{
			Members:      members,
			Candidates:   candidates,
			MissingGiven: false,
			Unregistered: []string{"eve", "frank", "grace", "heidi", "ivan", "judy", "ken"},
			CacheKnown:   true,
			OldestCache:  time.Date(2026, 11, 6, 9, 0, 0, 0, time.UTC),
			Verbose:      verbose,
			Now:          time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC),
		}
		out := renderWhatArePlaying(res)
		assertFenced(t, out)

		rows := 0
		for _, line := range strings.Split(out, "\n") {
			if strings.HasPrefix(line, "A Rather") {
				continue
			}
			if len(line) > 3 && line[0] >= '0' && line[0] <= '9' {
				rows++
			}
		}
		if rows > maxRows {
			t.Errorf("verbose=%v: rendered %d rows, over the %d cap", verbose, rows, maxRows)
		}
		if rows == 0 {
			t.Errorf("verbose=%v: rendered no rows at all:\n%s", verbose, out)
		}
		if verbose && !strings.Contains(out, fmt.Sprintf("%d matched, showing %d", len(candidates), rows)) {
			t.Errorf("verbose truncation count is wrong, got:\n%s", out)
		}
	}
}

// Truncating a sectioned layout is the case most likely to drop a closing
// fence or leave a dangling section header.
func TestRenderTruncatesSectionedLayout(t *testing.T) {
	libraryA := map[int64]int{}
	libraryB := map[int64]int{}
	names := map[int64]string{}
	for appID := int64(1); appID <= 300; appID++ {
		libraryA[appID] = 1
		names[appID] = fmt.Sprintf("Sectioned Long Game Title %d", appID)
		if appID%2 == 0 {
			libraryB[appID] = 1
		}
	}
	members := testMembers(libraryA, libraryB)
	candidates := intersectLibraries(members, names, 1)
	orderCandidates(candidates)

	res := baseResult()
	res.Members = members
	res.Candidates = candidates
	res.Verbose = true

	out := renderWhatArePlaying(res)
	assertFenced(t, out)

	// A header with no rows under it is worse than no section.
	lines := strings.Split(out, "\n")
	for idx, line := range lines {
		if !strings.HasPrefix(line, "──") {
			continue
		}
		if idx+2 >= len(lines) {
			t.Fatalf("section header %q has no column header or rows beneath it:\n%s", line, out)
		}
	}
}

func TestRenderStableAcrossRuns(t *testing.T) {
	first := renderWhatArePlaying(baseResult())
	for range 5 {
		if got := renderWhatArePlaying(baseResult()); got != first {
			t.Fatal("renderWhatArePlaying is not deterministic across runs")
		}
	}
}

func TestResolveRegisterTarget(t *testing.T) {
	const (
		registrar = steamRegistrarID
		someone   = "111111111111111111"
		other     = "222222222222222222"
	)

	tests := []struct {
		name        string
		invoker     string
		requested   string
		wantTarget  string
		wantOnBehal bool
		wantAllowed bool
	}{
		{
			name:    "anyone registers themselves by omitting the option",
			invoker: someone, requested: "",
			wantTarget: someone, wantOnBehal: false, wantAllowed: true,
		},
		{
			// Naming yourself explicitly must not be treated as acting on
			// someone else's behalf, or ordinary users would be refused.
			name:    "naming yourself is the same as omitting it",
			invoker: someone, requested: someone,
			wantTarget: someone, wantOnBehal: false, wantAllowed: true,
		},
		{
			name:    "registrar may register someone else",
			invoker: registrar, requested: someone,
			wantTarget: someone, wantOnBehal: true, wantAllowed: true,
		},
		{
			name:    "registrar registering themselves is not on behalf",
			invoker: registrar, requested: registrar,
			wantTarget: registrar, wantOnBehal: false, wantAllowed: true,
		},
		{
			name:    "anyone else may not register someone else",
			invoker: someone, requested: other,
			wantTarget: other, wantOnBehal: true, wantAllowed: false,
		},
		{
			// The obvious attack: target the registrar to borrow their rights.
			name:    "targeting the registrar grants nothing",
			invoker: someone, requested: registrar,
			wantTarget: registrar, wantOnBehal: true, wantAllowed: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target, onBehalf, allowed := resolveRegisterTarget(tt.invoker, tt.requested)
			if target != tt.wantTarget || onBehalf != tt.wantOnBehal || allowed != tt.wantAllowed {
				t.Errorf("resolveRegisterTarget(%q, %q) = (%q, %v, %v), want (%q, %v, %v)",
					tt.invoker, tt.requested, target, onBehalf, allowed,
					tt.wantTarget, tt.wantOnBehal, tt.wantAllowed)
			}
		})
	}
}
