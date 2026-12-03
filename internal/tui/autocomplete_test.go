package tui

import (
	"strings"
	"testing"
)

func TestFuzzyScore(t *testing.T) {
	cases := []struct {
		query string
		name  string
		want  int // -1 = no match; 0 = exact prefix
	}{
		{"", "/model", 0},
		{"/mod", "/model", 0},   // prefix match always ranks best
		{"/MODEL", "/model", 0}, // case-insensitive prefix
		{"/xyz", "/model", -1},  // no subsequence
		{"/tasks", "/tasks", 0}, // exact
	}
	for _, tc := range cases {
		got := fuzzyScore(tc.query, tc.name)
		if got != tc.want {
			t.Errorf("fuzzyScore(%q,%q) = %d, want %d", tc.query, tc.name, got, tc.want)
		}
	}
	// Contiguous subsequences beat gappy ones: /cnf matches the adjacent
	// run c-n-f in "/config", while /cfg skips over o,n and i.
	if fuzzyScore("/cnf", "/config") <= fuzzyScore("/cfg", "/config") {
		t.Errorf("expected /cnf (%d) to outrank /cfg (%d)",
			fuzzyScore("/cnf", "/config"), fuzzyScore("/cfg", "/config"))
	}
	// Prefix beats any subsequence.
	if fuzzyScore("/con", "/config") != 0 {
		t.Error("prefix match must score 0")
	}
}

func TestRankSuggestionsRecencyFirst(t *testing.T) {
	tr := &TUI{}
	tr.noteRecentCmd("/token")
	tr.noteRecentCmd("/model")
	tr.noteRecentCmd("/token") // re-use moves /token back to newest

	items := []acItem{
		{Name: "/help"}, {Name: "/model"}, {Name: "/zzz"}, {Name: "/token"},
	}
	tr.rankSuggestions(items)
	if items[0].Name != "/token" {
		t.Errorf("items[0] = %s, want /token (most recent)", items[0].Name)
	}
	if items[1].Name != "/model" {
		t.Errorf("items[1] = %s, want /model (second most recent)", items[1].Name)
	}
}

func TestRankSuggestionsUsageFirst(t *testing.T) {
	// C8: persisted usage history outranks session recency. /help was used
	// 3× total but not recently; /model was used once just now.
	tr := &TUI{}
	tr.cmdUsage = map[string]int{"/help": 3, "/model": 1}
	tr.noteRecentCmd("/model")

	items := []acItem{
		{Name: "/help"}, {Name: "/model"}, {Name: "/token"},
	}
	tr.rankSuggestions(items)
	if items[0].Name != "/help" {
		t.Errorf("items[0] = %s, want /help (3 uses beats 1)", items[0].Name)
	}
	if items[1].Name != "/model" {
		t.Errorf("items[1] = %s, want /model (recent, 1 use)", items[1].Name)
	}
}

func TestUsageHint(t *testing.T) {
	if usageHint("/lang") == "" {
		t.Error("/lang should carry an argument hint")
	}
	if usageHint("/help") != "" {
		t.Error("/help takes no args")
	}
}

func TestCompleteSlashCommandIncludesCustom(t *testing.T) {
	tr := &TUI{}
	// Built-in expansion still works.
	got, changed := tr.completeSlashCommand("/mem")
	if !changed || got != "/memory" {
		t.Errorf("/mem expanded to %q (changed=%v), want /memory", got, changed)
	}
	// Exact commands are never rewritten.
	got2, changed2 := tr.completeSlashCommand("/memory extra args")
	if changed2 || got2 != "/memory extra args" {
		t.Errorf("exact command rewritten: %q %v", got2, changed2)
	}
}

func TestSuggestionsOpenAutomaticallyWhileTyping(t *testing.T) {
	tu, _ := keyTUI(t)
	for _, r := range "/mod" {
		if !tu.handleKey(r) {
			t.Fatal("handleKey signalled exit")
		}
	}
	if !tu.acOpen || len(tu.acItems) == 0 {
		t.Fatal("typing /mod should open suggestions without Tab")
	}
	found := false
	for _, item := range tu.acItems {
		if item.Name == "/model" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("/model missing from automatic suggestions: %+v", tu.acItems)
	}

	// Editing after navigating starts again at the best match instead of
	// retaining a stale row from the previous, longer query.
	tu.acIdx = len(tu.acItems) - 1
	tu.handleKey('e') // /mode
	if tu.acIdx != 0 {
		t.Errorf("new query selection = %d, want 0", tu.acIdx)
	}
}

func TestExactSuggestionStaysFirstForEnter(t *testing.T) {
	tu, _ := keyTUI(t)
	tu.cmdUsage = map[string]int{"/model": 10}
	tu.setInput("/mode", len([]rune("/mode")))
	tu.updateSuggestions()
	if len(tu.acItems) == 0 || tu.acItems[0].Name != "/mode" {
		t.Fatalf("exact /mode should outrank fuzzy /model despite usage: %+v", tu.acItems)
	}

	tu.models = []string{"gpt-4o-mini", "gpt-4o"}
	items := tu.argSuggestions("/model", "gpt-4o")
	if len(items) == 0 || items[0].Name != "gpt-4o" {
		t.Fatalf("exact argument should be first: %+v", items)
	}
}

func TestEmptyPromptLeavesArrowsForHistory(t *testing.T) {
	tu, _ := keyTUI(t)
	tu.pushHistory("earlier prompt")
	tu.updateSuggestions()
	if tu.acOpen {
		t.Fatal("empty prompt must not open the full command list")
	}
	tu.csiArrowUp()
	if got := draft(tu); got != "earlier prompt" {
		t.Errorf("↑ on empty prompt = %q, want history recall", got)
	}
}

func TestSuggestionArrowsWrapAndEnterChooses(t *testing.T) {
	tu, cb := keyTUI(t)
	tu.setInput("/com", 4)
	tu.acOpen = true
	tu.acItems = []acItem{{Name: "/compact"}, {Name: "/config"}}
	tu.acIdx = 0

	tu.csiArrowUp()
	if tu.acIdx != 1 {
		t.Fatalf("↑ from first row = %d, want wrap to last", tu.acIdx)
	}
	tu.csiArrowDown()
	if tu.acIdx != 0 {
		t.Fatalf("↓ from last row = %d, want wrap to first", tu.acIdx)
	}
	tu.csiArrowDown()
	if !tu.handleKey('\r') {
		t.Fatal("Enter signalled exit")
	}
	if got := draft(tu); got != "/config " {
		t.Errorf("Enter selected %q, want /config plus argument space", got)
	}
	if len(cb.fwd) != 0 {
		t.Errorf("selection Enter dispatched too early: %v", cb.fwd)
	}
}

func TestEnterFileSuggestionPreservesAtPrefix(t *testing.T) {
	tu, _ := keyTUI(t)
	tu.setInput("please inspect @ma", len([]rune("please inspect @ma")))
	tu.acOpen = true
	tu.acItems = []acItem{{Name: "main.go"}}
	tu.acIdx = 0
	tu.handleKey('\r')
	if got := draft(tu); got != "please inspect @main.go " {
		t.Errorf("Enter file suggestion = %q, want preserved @ reference", got)
	}
}

func TestAutocompleteHintsUseEnterNotTab(t *testing.T) {
	for _, lang := range []string{langZhCN, langZhTW, langEn} {
		tu := &TUI{lang: lang, rawMode: true, acOpen: true, acItems: []acItem{{Name: "/help"}}}
		hint := tu.tstr("ac.hint")
		if strings.Contains(strings.ToLower(hint), "tab") {
			t.Errorf("%s hint still advertises Tab: %q", lang, hint)
		}
		if !strings.Contains(hint, "Enter") {
			t.Errorf("%s hint does not advertise Enter: %q", lang, hint)
		}
		lines := tu.autocompleteLines(80)
		if len(lines) < 2 || !strings.Contains(lines[1], "(enter)") {
			t.Errorf("%s selected row missing Enter affordance: %q", lang, lines)
		}
	}
	for _, hint := range inputPlaceholderHints {
		if strings.Contains(strings.ToLower(hint), "tab") {
			t.Errorf("input placeholder still advertises Tab: %q", hint)
		}
	}
}
