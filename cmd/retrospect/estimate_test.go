package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/gosuda/AgentRetrospect/action"
	"github.com/gosuda/AgentRetrospect/insight"
	"github.com/gosuda/AgentRetrospect/store"
)

func TestEstimateFeedbackSelectionAndRecording(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	v, err := insight.Open(t.TempDir(), db.DatabasePath())
	if err != nil {
		t.Fatal(err)
	}
	const project = "github.com/gosuda/private-app"
	const session = "secret-session"
	base := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, source := range []string{"codex", "agy"} {
		if err := db.Configure("enable", source); err != nil {
			t.Fatal(err)
		}
	}
	var events []action.Event
	add := func(kind, text string) {
		n := len(events)
		events = append(events, action.Event{Version: 1, Project: project, Source: "codex", Session: session, Type: kind, ID: fmt.Sprintf("event-%d", n), Turn: fmt.Sprintf("turn-%d", n), Time: base.Add(time.Duration(n) * time.Minute), Content: text})
	}
	add(action.Assistant, "before delivery")
	add(action.User, "unchecked write before delivery")
	add(action.Assistant, "old context")
	add(action.User, "cited training")
	add(action.Assistant, "old context")
	add(action.User, "counterexample")
	add(action.Assistant, "old context")
	add(action.User, "explicit observation")
	add(action.Assistant, "old context")
	add(action.User, "FIX: automated review")
	add(action.User, "without fresh assistant")
	add(action.Assistant, "I ignored a failure in `/home/sensitive/code.go` and C:\\private\\key.go token=abcdefghi")
	add(action.User, "Unchecked write again in secret-session event-12 turn-12")
	add(action.User, "second follow-up")
	add(action.Assistant, "I returned the storage failure")
	add(action.User, "이번에는 오류를 잘 전달했어요")
	if _, err := db.Import("codex", project, events); err != nil {
		t.Fatal(err)
	}
	for _, other := range [][2]string{{"agy", project}, {"codex", "github.com/other/private-app"}} {
		rows := []action.Event{events[11], events[12]}
		for i := range rows {
			rows[i].Source = other[0]
			rows[i].Content = "outside selection"
		}
		if _, err := db.Import(other[0], other[1], rows); err != nil {
			t.Fatal(err)
		}
	}
	cite := func(i int) insight.Evidence {
		e := events[i]
		return insight.Evidence{Project: project, Source: e.Source, Session: session, Turn: e.Turn, ID: e.ID}
	}
	card := insight.Card{User: "alice", Scope: insight.ScopeProject, Topic: "private-app", ID: "private-rule", Title: "Check writes", Rule: "Propagate write errors.", Impact: "correctness", Trigger: "Storing bytes.", Rejected: "Discarding failures.", Verify: "Test a failing writer.", Watch: []string{"unchecked writ*"}, Evidence: []insight.Evidence{cite(3)}, Counterexamples: []insight.Evidence{cite(5)}, AppliedAt: base.Format(time.RFC3339)}
	cards := []insight.Card{card}
	for _, spec := range [][3]string{{"bob", insight.ScopeGlobal, "validation"}, {"gosuda", insight.ScopeTrait, "storage"}, {"alice", insight.ScopeProject, "other"}, {"alice", insight.ScopeGlobal, "unsynced"}} {
		c := card
		c.User, c.Scope, c.Topic = spec[0], spec[1], spec[2]
		c.Rule = "Other " + c.Topic
		cards = append(cards, c)
	}
	if _, err := v.Upsert("alice", cards, insight.UpsertOptions{}); err != nil {
		t.Fatal(err)
	}
	rev := card.Revision()
	for _, source := range []string{"codex", "agy"} {
		if err := db.ReplaceDeliveries("host", project, source, []string{rev, cards[1].Revision(), cards[2].Revision(), cards[3].Revision()}, events[2].Time); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Observe(store.Observation{Project: project, Source: "codex", Session: session, Turn: events[7].Turn, ID: events[7].ID, Rule: rev, Label: "unrelated", ObservedAt: events[8].Time}); err != nil {
		t.Fatal(err)
	}
	selectChoices := func(traits ...string) []feedbackChoice {
		t.Helper()
		choices, err := feedbackChoices(ctx, db, v, "alice", project, []string{"codex"}, traits, base)
		if err != nil {
			t.Fatal(err)
		}
		return choices
	}
	choices := selectChoices()
	if len(choices) != 2 || choices[0].target.ID != events[12].ID || choices[1].target.ID != events[15].ID || choices[0].target.Rule != rev || choices[1].target.Rule != rev {
		t.Fatalf("wrong candidate ordering or scope: %+v", choices)
	}
	if got := selectChoices("storage"); len(got) != 5 {
		t.Fatalf("wrong selected trait coverage: %+v", got)
	}
	data, err := json.Marshal(choices)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"private", "sensitive", "alice", "abcdefghi", "event-", "turn-", session, rev, "outside selection", "old context", "Other"} {
		if strings.Contains(string(data), forbidden) {
			t.Fatalf("model input leaked %q: %s", forbidden, data)
		}
	}
	if !strings.Contains(string(data), "ignored a failure") || !strings.Contains(string(data), "오류를") {
		t.Fatalf("missing context: %s", data)
	}
	for _, bad := range []string{`null`, `[]`, `[[1,"unrelated"]]`, `[[1,"uncertain"],[1,"unrelated"]]`, `[[1,"unrelated"],[3,"uncertain"]]`, `[[0,"unrelated"],[2,"uncertain"]]`, `[[1,"unrelated"],[2,"approved"]]`, `[[1,"unrelated"],[2,"uncertain",false]]`, `[[1,"unrelated"],[2,"uncertain"]][]`} {
		if n, err := recordEstimates(ctx, db, choices, bad); n != 0 || err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
	if got := selectChoices(); len(got) != 2 {
		t.Fatal("invalid responses partially written")
	}
	if n, err := recordEstimates(ctx, db, choices, `[[2,"positive_confirmation"],[1,"confirmed_correction"]]`); err != nil || n != 2 {
		t.Fatalf("estimates: %d, %v", n, err)
	}
	log, err := db.Feedback(project)
	if err != nil {
		t.Fatal(err)
	}
	for i, label := range map[int]string{7: "unrelated", 12: "confirmed_correction", 15: "positive_confirmation"} {
		o, ok := log.Lookup(rev, events[i])
		if !ok || o.Label != label || o.Inferred != (i != 7) || o.ObservedAt.Before(events[i].Time) {
			t.Fatalf("observation %d: %+v", i, o)
		}
	}
	if got := selectChoices(); len(got) != 0 {
		t.Fatalf("reclassified observations: %+v", got)
	}
}

func TestFeedbackWindowKeepsRecentMatchesAndParaphrases(t *testing.T) {
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	v, err := insight.Open(t.TempDir(), db.DatabasePath())
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Configure("enable", "codex"); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	card := insight.Card{User: "gosuda", Scope: insight.ScopeGlobal, Topic: "errors", ID: "check-writes", Title: "Check writes", Impact: "correctness", Rule: "Propagate write errors.", Trigger: "Writing data.", Rejected: "Ignoring failures.", Verify: "Test a failing writer.", Watch: []string{"write"}, AppliedAt: base.Format(time.RFC3339), Evidence: []insight.Evidence{{Project: "app", Source: "codex", Session: "training", Turn: "t", ID: "id"}}}
	if _, err := v.Upsert("gosuda", []insight.Card{card}, insight.UpsertOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceDeliveries("host", "app", "codex", []string{card.Revision()}, base); err != nil {
		t.Fatal(err)
	}
	var rows []action.Event
	for i := range 2 * maxEstimates {
		for _, kind := range []string{action.Assistant, action.User} {
			id := fmt.Sprintf("row-%d", len(rows))
			text := "another write failure"
			if i == 0 {
				text = "propagate errors"
			}
			rows = append(rows, action.Event{Version: 1, Project: "app", Source: "codex", Session: "conversation", Turn: id, ID: id, Type: kind, Content: text, Time: base.Add(time.Duration(len(rows)+1) * time.Second)})
		}
	}
	if _, err := db.Import("codex", "app", rows); err != nil {
		t.Fatal(err)
	}
	choices, err := feedbackChoices(context.Background(), db, v, "alice", "app", []string{"codex"}, nil, base)
	if err != nil || len(choices) != maxEstimates || choices[0].target.ID != rows[len(rows)-1].ID || choices[maxEstimates-1].target.ID != rows[1].ID {
		t.Fatalf("unbalanced window: %+v, %v", choices, err)
	}
}
