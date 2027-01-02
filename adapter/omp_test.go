package adapter

import (
	"strings"
	"testing"

	"github.com/gosuda/AgentRetrospect/action"
)

func TestOMPBranchAncestryAndVisibility(t *testing.T) {
	const transcript = `{"type":"title","title":"Private"}
{"type":"session","version":3,"id":"child","cwd":"/src","branchOf":"root","forkedAt":"f"}
{"type":"message","id":"f","message":{"role":"user","content":"copied"}}
{"type":"message","id":"a","parentId":"f","timestamp":"2026-05-02T00:00:01Z","message":{"role":"user","content":[{"type":"text","text":"Test it"},{"type":"image","data":"private"}]}}
{"type":"message","id":"b","parentId":"a","timestamp":"2026-05-02T00:00:02Z","message":{"role":"assistant","content":[{"type":"toolCall","text":"private"}],"usage":{"totalTokens":25}}}
{"type":"message","id":"c","parentId":"b","message":{"role":"toolResult","content":"private"}}
{"type":"message","id":"d","parentId":"c","message":{"role":"user","synthetic":true,"content":"auto"}}
{"type":"message","id":"e","parentId":"c","timestamp":"2026-05-02T00:00:03Z","message":{"role":"user","content":"Another path"}}
{"type":"message","id":"g","parentId":"d","timestamp":"2026-05-02T00:00:04Z","message":{"role":"assistant","provider":"local","model":"sample","content":[{"type":"thinking","text":"private"},{"type":"text","text":"Tests passed"}]}}`
	var got []action.Event
	if err := OMP(strings.NewReader(transcript), func(e action.Event) error { got = append(got, e); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 || got[0].Content != "Test it" || got[0].Workspace != "/src" || got[1].Type != action.UsageOnly || got[1].Usage.Tokens != 25 || got[2].Turn != "e" {
		t.Fatalf("unexpected branch: %+v", got)
	}
	a := got[3]
	if a.Type != action.Assistant || a.Content != "Tests passed" || a.Turn != "a" || a.Session != "child" || a.Provider != "local" || a.Usage != nil || a.Time.Second() != 4 {
		t.Fatalf("unexpected assistant: %+v", a)
	}
}

func TestOMPHiddenBlocksPreserveUsageAndRawText(t *testing.T) {
	const input = `{"type":"session","id":"s"}
{"type":"message","id":"u","message":{"role":"user","content":[{"type":"text","synthetic":true,"text":"private"},{"type":"text","text":"  keep  "},{"type":"text","ignored":true,"text":"private"},{"type":"text","text":"spacing"}]}}
{"type":"message","id":"a","message":{"role":"assistant","content":[{"type":"text","ignored":true,"text":"private"}],"usage":{"totalTokens":7}}}`
	var got []action.Event
	err := OMP(strings.NewReader(input), func(e action.Event) error {
		got = append(got, e)
		return nil
	})
	if err != nil || len(got) != 2 || got[0].Type != action.User || got[0].Content != "  keep  \nspacing" {
		t.Fatal(got, err)
	}
	if a := got[1]; a.Type != action.UsageOnly || a.Content != "" || a.Turn != "u" || a.Usage == nil || a.Usage.Tokens != 7 {
		t.Fatal(a)
	}
}
