package action

import (
	"testing"
	"time"
)

func TestContextBoundaries(t *testing.T) {
	rows := []Event{
		message(-1, "a", "s", "old", Assistant, "outside"),
		message(0, "a", "s", "one", User, "커밋 후 푸시"),
		message(1, "a", "s", "one", Assistant, "verified"),
		message(2, "b", "s", "old", Assistant, "Choose a branch?"),
		message(3, "b", "s", "two", User, "작업한거 커밋 푸시"),
		message(4, "b", "s", "two", Assistant, "working"),
		message(5, "b", "s", "two", Assistant, "done"),
		message(6, "b", "s", "other", Assistant, "wrong branch"),
		message(7, "b", "s", "three", User, "수정 후 푸시"),
		message(8, "b", "s", "four", User, "커밋 푸시 하지마"),
		message(9, "b", "s", "five", User, "커밋 푸시"),
		message(10, "b", "s", "five", Assistant, "outside"),
	}
	opts := ReportOptions{Project: "app", From: day, Until: day.Add(10 * time.Hour)}
	r := analyze(t, rows, opts)
	if len(r.Patterns) != 2 || r.Patterns[0].Kind != "instruction" || r.Patterns[1].Kind != "retry" {
		t.Fatal(r.Patterns)
	}
	id := r.Patterns[0].ID
	p, err := Context(rows, opts, id, 4)
	if err != nil || p.Occurrences != 4 || len(p.Examples) != 4 {
		t.Fatal(p, err)
	}
	a, b, c := p.Examples[0], p.Examples[1], p.Examples[3]
	if a.After != nil || b.Before != nil || b.After.Excerpt != "verified" || c.Before.Excerpt != "Choose a branch?" || c.After.Excerpt != "done" {
		t.Fatal(p)
	}
	limited, err := Context(rows, opts, id, 2)
	if err != nil || len(limited.Examples) != 2 || limited.Examples[1].Request.Source != "a" {
		t.Fatal(limited, err)
	}
	opts.Project = "other"
	if _, err := Context(rows, opts, id, 1); err == nil {
		t.Fatal("leaked project")
	}
}
