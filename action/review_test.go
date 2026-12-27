package action_test

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/gosuda/AgentRetrospect/action"
	"github.com/gosuda/AgentRetrospect/skill"
	"github.com/gosuda/AgentRetrospect/store"
)

func TestFollowUpMeasuresOnlyNewWorkAndRevokesPlans(t *testing.T) {
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2025, 2, 1, 0, 0, 0, 0, time.UTC)
	prompt := func(id, text string, hour int) action.Event {
		return action.Event{Version: 1, Source: "custom", Project: "app", Session: "s", Turn: id, ID: id, Type: action.User, Time: base.Add(time.Duration(hour) * time.Hour), Content: text}
	}
	events := []action.Event{prompt("1", "Run tests", 0), prompt("2", "Run tests", 1), prompt("3", "Check documentation", 3)}
	opts := action.ReportOptions{Project: "app", Min: 2}
	report, err := action.Analyze(events, opts)
	if err != nil || len(report.Patterns) != 1 {
		t.Fatal(report, err)
	}
	trial := action.Decision{Pattern: report.Patterns[0].ID, Kind: "instruction", Action: "try", Reason: "forgot tests", Plan: "Use CI", Hits: 2, Prompts: 2, At: base.Add(2 * time.Hour)}
	for _, outcome := range []string{"keep", "revise", "stop"} {
		if err := db.SaveDecision("app", time.Time{}, trial); err != nil {
			t.Fatal(err)
		}
		var text bytes.Buffer
		answer := "The scope changed\n" + outcome + "\n"
		if outcome == "revise" {
			answer += "Test only changed packages\n"
		}
		err := action.Review(context.Background(), events, []action.Decision{trial}, action.ReviewOptions{ReportOptions: opts, Save: db.SaveDecision}, strings.NewReader(answer+"yes\n"), &text)
		if err != nil {
			t.Fatal(err)
		}
		history, err := db.History("app")
		if err != nil || len(history) != 2 {
			t.Fatal(history, text.String(), err)
		}
		d := history[1]
		if d.Hits != 0 || d.Prompts != 1 || d.Action != outcome || !d.From.Equal(trial.At) || d.Reason != "The scope changed" {
			t.Fatal(d)
		}
		plans := skill.Brief(history)
		switch outcome {
		case "stop":
			if len(plans) != 0 {
				t.Fatal("stale plan handed off", plans)
			}
		case "revise":
			if len(plans) != 1 || plans[0].Plan != "Test only changed packages" {
				t.Fatal(plans)
			}
		case "keep":
			if len(plans) != 1 || plans[0].Plan != trial.Plan {
				t.Fatal(plans)
			}
		}
		if err := db.ClearReviews("app"); err != nil {
			t.Fatal(err)
		}
	}
}
