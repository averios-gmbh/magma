package agent

import (
	"testing"
	"time"

	adksession "google.golang.org/adk/session"
)

func TestExtractStateDeltasSplitsByPrefix(t *testing.T) {
	app, user, session := extractStateDeltas(map[string]any{
		"app:theme": "dark",
		"user:lang": "de",
		"plain":     "value",
		"temp:note": "draft",
	})

	if got, want := app, map[string]any{"theme": "dark"}; len(got) != len(want) || got["theme"] != want["theme"] {
		t.Errorf("app delta = %v, want %v", got, want)
	}
	if got := user["lang"]; got != "de" {
		t.Errorf("user delta lang = %v, want de", got)
	}
	if got := session["plain"]; got != "value" {
		t.Errorf("session delta plain = %v, want value", got)
	}
	if _, ok := session["temp:note"]; ok {
		t.Errorf("a temporary key stayed in the session delta: %v", session)
	}
}

func TestMergeStatesPutsThePrefixesBack(t *testing.T) {
	merged := mergeStates(
		map[string]any{"theme": "dark"},
		map[string]any{"lang": "de"},
		map[string]any{"plain": "value"},
	)

	if merged["app:theme"] != "dark" {
		t.Errorf("app key = %v, want app:theme", merged)
	}
	if merged["user:lang"] != "de" {
		t.Errorf("user key = %v, want user:lang", merged)
	}
	if merged["plain"] != "value" {
		t.Errorf("session key = %v, want plain", merged)
	}
}

func TestTrimTempDeltaDropsTemporaryKeys(t *testing.T) {
	event := &adksession.Event{
		Actions: adksession.EventActions{
			StateDelta: map[string]any{"keep": 1, "temp:drop": 2},
		},
	}

	trimmed := trimTempDelta(event)
	if _, ok := trimmed.Actions.StateDelta["temp:drop"]; ok {
		t.Errorf("the temporary key stayed: %v", trimmed.Actions.StateDelta)
	}
	if trimmed.Actions.StateDelta["keep"] != 1 {
		t.Errorf("a session key was dropped: %v", trimmed.Actions.StateDelta)
	}
	// The original event keeps its temporary key, the trim copies.
	if _, ok := event.Actions.StateDelta["temp:drop"]; !ok {
		t.Errorf("the original event was mutated: %v", event.Actions.StateDelta)
	}
}

func TestRecentEventsKeepsTheMostRecent(t *testing.T) {
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	events := []*adksession.Event{
		{Timestamp: base},
		{Timestamp: base.Add(time.Minute)},
		{Timestamp: base.Add(2 * time.Minute)},
	}

	kept := recentEvents(events, 2, time.Time{})
	if len(kept) != 2 {
		t.Fatalf("kept %d events, want 2", len(kept))
	}
	if !kept[0].Timestamp.Equal(base.Add(time.Minute)) {
		t.Errorf("first kept event = %v, want the one after the base", kept[0].Timestamp)
	}

	kept = recentEvents(events, 0, base.Add(90*time.Second))
	if len(kept) != 1 {
		t.Fatalf("kept %d events after the cut, want 1", len(kept))
	}
}

// TestSessionAppendKeepsTheObjectInStep guards the bug that hid every turn from
// the model: the runner reads the events back from the session object it holds,
// so AppendEvent has to add the event there too, not only to the store.
func TestSessionAppendKeepsTheObjectInStep(t *testing.T) {
	session := &mongoSession{
		sessionID: "s",
		state:     &mongoState{state: map[string]any{}},
	}

	session.append(&adksession.Event{Timestamp: time.Now()}, map[string]any{"key": "value"})

	if session.Events().Len() != 1 {
		t.Fatalf("the session carries %d events, want 1", session.Events().Len())
	}
	if got, err := session.State().Get("key"); err != nil || got != "value" {
		t.Fatalf("state key = %v (%v), want value", got, err)
	}
}
