package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/gosuda/AgentRetrospect/action"
	"github.com/gosuda/AgentRetrospect/insight"
	"github.com/gosuda/AgentRetrospect/store"
)

func TestRepeatedProposalBoundaries(t *testing.T) {
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	v, err := insight.Open(t.TempDir(), db.DatabasePath())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	const project = "github.com/example/app"
	since := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	sources := []string{"codex"}
	for _, projects := range [][]string{nil, {"*"}, {project, "/private/app"}, {"https://github.com/example/app.git"}} {
		if _, err := proposeRepeated(ctx, db, v, "dev", projects, sources, since); err == nil {
			t.Errorf("accepted invalid project selection %v", projects)
		}
	}
	if n, err := proposeRepeated(ctx, db, v, "dev", []string{project}, sources, since); n != 0 || err != nil {
		t.Fatalf("empty history: %d, %v", n, err)
	}
	for _, source := range []string{"codex", "agy"} {
		if err := db.Configure("enable", source); err != nil {
			t.Fatal(err)
		}
	}
	add := func(source, proj, session string, start time.Time) {
		t.Helper()
		var rows []action.Event
		for i, text := range []string{"initial request", "assistant content", "FIX: synthetic review", strings.Repeat("x", 1537), "Remove the unchecked write.", "Check the write error."} {
			kind := action.User
			if i == 1 {
				kind = action.Assistant
			}
			id := string(rune('a' + i))
			rows = append(rows, action.Event{Version: 1, Source: source, Project: proj, Session: session, ID: id, Turn: id,
				Type: kind, Content: text, Time: start.Add(time.Duration(i) * time.Second)})
		}
		if _, err := db.Import(source, proj, rows); err != nil {
			t.Fatal(err)
		}
	}
	add("codex", project, "old", since.Add(-time.Hour))
	add("agy", project, "unselected", since)
	add("codex", "github.com/other/app", "other", since)
	add("codex", project, "private-one", since)
	messages, err := proposalMessages(ctx, db, project, sources, since)
	if err != nil || len(messages) != 0 {
		t.Fatalf("only one authorized session: %v, %v", messages, err)
	}
	add("codex", project, "private-two", since.Add(time.Minute))
	messages, err = proposalMessages(ctx, db, project, sources, since)
	if err != nil || len(messages) != 4 {
		t.Fatalf("expected two follow-ups per session: %v, %v", messages, err)
	}
	data, err := json.Marshal(messages)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{project, "private-", "initial request", "assistant content", "synthetic review"} {
		if strings.Contains(string(data), forbidden) {
			t.Fatalf("leaked %q in model input", forbidden)
		}
	}
	const valid = `[{"id":"check-write","title":"Check writes","impact":"correctness","rule":"Propagate write errors.","rejected":"Ignoring write errors.","trigger":"Writing data.","verify":"Test a failing writer.","watch":["unchecked writ*"],"refs":[1,3]}]`
	for _, bad := range []string{
		"null", valid + "[]", strings.Replace(valid, `"id"`, `"scope":"global","id"`, 1),
		strings.Replace(valid, "1,3", "1,2", 1), strings.Replace(valid, "1,3", "1,3,3", 1),
		strings.Replace(valid, "1,3", "1,5", 1), strings.Replace(valid, "1,3", "0,3", 1),
		strings.Replace(valid, "Check writes", "Reply in Korean", 1),
		strings.Replace(valid, `"watch":["unchecked writ*"],`, "", 1),
		strings.Replace(valid, `"unchecked writ*"`, "", 1),
		strings.Replace(valid, "unchecked writ*", "undefined variable", 1),
		strings.Replace(valid, "unchecked writ*", "*", 1),
		strings.Replace(valid, "unchecked writ*", "w*", 1),
		strings.Replace(valid, "unchecked writ*", `write","WRITE`, 1),
		strings.Replace(valid, "unchecked writ*", `write","wri*","writ*","wr*","rem*","remo*","remove","unchecked","uncheck*`, 1),
	} {
		if _, err := stageRepeated(db, v, "dev", project, messages, bad); err == nil {
			t.Errorf("accepted invalid proposal %s", bad)
		}
	}
	if n, err := stageRepeated(db, v, "dev", project, messages, valid); err != nil || n != 1 {
		t.Fatalf("stage: %d, %v", n, err)
	}
	filter := insight.ListFilter{Users: []string{"dev"}}
	if live, err := v.List(filter); err != nil || len(live) != 0 {
		t.Fatalf("unexpected live rules: %v, %v", live, err)
	}
	filter.Staged = true
	staged, err := v.List(filter)
	if err != nil || len(staged) != 1 || staged[0].State != insight.StateCandidate || staged[0].Scope != insight.ScopeProject || staged[0].Topic != "app" || len(staged[0].Evidence) != 2 {
		t.Fatalf("invalid staged rules: %v, %v", staged, err)
	}
	if got := staged[0].Watch; len(got) != 1 || got[0] != "unchecked writ*" {
		t.Fatalf("wrong staged watch probes: %v", got)
	}
	for _, e := range staged[0].Evidence {
		if e.Project != project || e.Source != "codex" || e.ID != "e" {
			t.Fatalf("unexpected citation: %+v", e)
		}
	}
	renamed := strings.NewReplacer("check-write", "handle-write", "Propagate", "Return", "1,3", "3,1").Replace(valid)
	if n, err := stageRepeated(db, v, "dev", project, messages, renamed); err != nil || n != 0 {
		t.Fatalf("duplicate evidence: %d, %v", n, err)
	}
	if err := db.Delete(project, "codex", "private-two"); err != nil {
		t.Fatal(err)
	}
	if _, err := stageRepeated(db, v, "dev", project, messages, valid); err == nil {
		t.Fatal("accepted stale citations after deletion")
	}
}
