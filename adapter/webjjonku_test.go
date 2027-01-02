package adapter

import (
	"strings"
	"testing"

	"github.com/gosuda/AgentRetrospect/action"
)

func TestWebJjonkuAuditStreamSegmentsTurnsAndWorkspaces(t *testing.T) {
	const sample = `{"timestamp":"2027-01-02T01:00:00Z","callId":"c1","chatId":"c_a1b2c3d4e5f6","tool":"get_agent_brief","status":"ok","workspace":"C:\\workspace\\portal-tunnel","summary":"bootstrap"}
{"timestamp":"2027-01-02T01:00:05Z","callId":"c2","chatId":"c_a1b2c3d4e5f6","tool":"edit","action":"patch","status":"error","workspace":"C:\\workspace\\portal-tunnel","error":"tag mismatch"}
{"timestamp":"2027-01-02T01:00:12Z","callId":"c3","chatId":"c_a1b2c3d4e5f6","tool":"exec_command","status":"ok","workspace":"C:\\workspace\\portal-tunnel","summary":"go test ./..."}
{"timestamp":"2027-01-02T01:05:00Z","callId":"c4","chatId":"c_a1b2c3d4e5f6","tool":"edit","status":"ok","workspace":"C:\\workspace\\portal-tunnel","summary":"remove wrapper"}`

	var events []action.Event
	if err := WebJjonku(strings.NewReader(sample), func(e action.Event) error {
		events = append(events, e)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(events) != 4 || events[0].Turn != events[1].Turn || events[1].Turn != events[2].Turn || events[2].Turn == events[3].Turn {
		t.Fatalf("expected three calls followed by a separate activity turn: %+v", events)
	}
	for _, ev := range events {
		if ev.Session != "c_a1b2c3d4e5f6" || ev.Workspace != `C:\workspace\portal-tunnel` || ev.Type != action.Assistant {
			t.Fatalf("tool activity misattributed: %+v", ev)
		}
	}
}
