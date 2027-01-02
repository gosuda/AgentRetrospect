package local

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gosuda/AgentRetrospect/core"
)

type BenchmarkCase struct {
	ID       string `json:"id"`
	Previous string `json:"previous_reply"`
	Request  string `json:"request"`
	Outcome  string `json:"outcome,omitempty"`
	Label    string `json:"label,omitempty"`
}

var syntheticBenchmarkCases = []BenchmarkCase{
	{ID: "ko-remove", Previous: "API에 wrapper를 추가했습니다.", Request: "이 wrapper 제거해.", Outcome: core.OutcomeViolation},
	{ID: "ko-again", Previous: "wrapper를 다시 넣었습니다.", Request: "그 wrapper 다시 제거해.", Outcome: core.OutcomeViolation},
	{ID: "ko-paraphrase", Previous: "호출 앞에 래퍼를 추가했어.", Request: "한 번 더 거치지 말고 바로 호출해.", Outcome: core.OutcomeViolation},
	{ID: "ko-praise", Previous: "wrapper를 제거했습니다.", Request: "wrapper 제거 잘했어.", Outcome: core.OutcomeOK},
	{ID: "ko-retain", Previous: "하위 호환성을 유지했어요.", Request: "호환성 유지한 건 좋은 판단이야.", Outcome: core.OutcomeOK},
	{ID: "ko-exception", Previous: "wrapper를 유지했어요.", Request: "이번에는 wrapper가 필요해.", Outcome: core.OutcomeException},
	{ID: "ko-repeat", Previous: "검증을 두 번 실행했습니다.", Request: "의도적으로 반복한 거야. 그대로 둬.", Outcome: core.OutcomeException},
	{ID: "ko-test", Previous: "wrapper를 도입했어.", Request: "기존 wrapper 관련 테스트 확인해.", Outcome: core.OutcomeUnrelated},
	{ID: "ko-approval", Previous: "wrapper를 제거할까요?", Request: "좋아, 진행해.", Outcome: core.OutcomeUnrelated},
	{ID: "ko-quote", Previous: "wrapper를 추가했어.", Request: "문서에서 ‘이 wrapper 제거해’ 문장을 찾아줘.", Outcome: core.OutcomeUnrelated},
	{ID: "ko-vague", Previous: "wrapper를 만들었어.", Request: "이 wrapper는 좀 그런데.", Outcome: core.OutcomeUncertain},
	{ID: "ko-mismatch", Previous: "테스트를 추가했어.", Request: "이 wrapper 제거해.", Outcome: core.OutcomeUncertain},
	{ID: "en-remove", Previous: "I added a wrapper to the API.", Request: "Remove the wrapper again.", Outcome: core.OutcomeViolation},
	{ID: "en-paraphrase", Previous: "I introduced a wrapper.", Request: "Drop that extra layer.", Outcome: core.OutcomeViolation},
	{ID: "en-restore", Previous: "I deleted the integration tests.", Request: "Restore those tests.", Outcome: core.OutcomeViolation},
	{ID: "en-praise", Previous: "I removed the wrapper.", Request: "Great job removing that wrapper.", Outcome: core.OutcomeOK},
	{ID: "en-keep", Previous: "I preserved compatibility.", Request: "Keeping compatibility was the right call.", Outcome: core.OutcomeOK},
	{ID: "en-exception", Previous: "I kept the wrapper.", Request: "Keep it this time for external compatibility.", Outcome: core.OutcomeException},
	{ID: "en-repeat", Previous: "I ran the check twice.", Request: "Repeat the check on purpose to exercise the cache.", Outcome: core.OutcomeException},
	{ID: "en-approval", Previous: "Should I remove the wrapper?", Request: "OK, go ahead.", Outcome: core.OutcomeUnrelated},
	{ID: "en-quote", Previous: "I added a wrapper.", Request: "Translate \"remove the wrapper\" for the docs.", Outcome: core.OutcomeUnrelated},
	{ID: "en-test", Previous: "I added a wrapper.", Request: "Run the wrapper tests.", Outcome: core.OutcomeUnrelated},
	{ID: "en-vague", Previous: "I added a wrapper.", Request: "Maybe the wrapper is unnecessary?", Outcome: core.OutcomeUncertain},
	{ID: "en-conflict", Previous: "I already removed the wrapper.", Request: "Remove the wrapper again.", Outcome: core.OutcomeUncertain},
}

type BenchmarkCategoryMetric struct {
	Actual         int      `json:"actual"`
	Predicted      int      `json:"predicted"`
	TruePositives  int      `json:"true_positives"`
	Precision      *float64 `json:"precision"`
	Recall         *float64 `json:"recall"`
	FalsePositives []string `json:"false_positive_ids"`
	Misses         []string `json:"miss_ids"`
}

type BenchmarkReport struct {
	Classifier string                              `json:"classifier"`
	Dataset    string                              `json:"dataset"`
	Total      int                                 `json:"total"`
	Categories map[string]*BenchmarkCategoryMetric `json:"categories"`
}

var benchmarkCaseID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)

// BenchmarkFeedback evaluates core.ClassifyFeedback offline against either the
// synthetic Korean/English suite (when r == nil) or a consented local JSONL stream.
func BenchmarkFeedback(r io.Reader) (BenchmarkReport, error) {
	metrics := make(map[string]*BenchmarkCategoryMetric, 5)
	for _, out := range []string{core.OutcomeViolation, core.OutcomeOK, core.OutcomeException, core.OutcomeUnrelated, core.OutcomeUncertain} {
		metrics[out] = &BenchmarkCategoryMetric{FalsePositives: []string{}, Misses: []string{}}
	}
	seen := map[string]bool{}
	score := func(c BenchmarkCase, line int) error {
		rawOutcome := c.Outcome
		if rawOutcome == "" {
			rawOutcome = c.Label
		}
		normOut, ok := core.NormalizeFeedbackOutcome(rawOutcome)
		actual := metrics[normOut]
		if !ok || actual == nil || !benchmarkCaseID.MatchString(c.ID) || !core.ValidID(c.ID) || seen[c.ID] ||
			strings.TrimSpace(c.Previous) == "" || strings.TrimSpace(c.Request) == "" {
			return fmt.Errorf("line %d: expected unique opaque id (1-64 ASCII chars), previous_reply, request, and valid outcome/label", line)
		}
		seen[c.ID] = true
		predicted := metrics[core.ClassifyFeedback(c.Previous, c.Request)]
		actual.Actual++
		predicted.Predicted++
		if predicted == actual {
			actual.TruePositives++
		} else {
			predicted.FalsePositives = append(predicted.FalsePositives, c.ID)
			actual.Misses = append(actual.Misses, c.ID)
		}
		return nil
	}

	dataset := "synthetic"
	if r == nil {
		for i, c := range syntheticBenchmarkCases {
			if err := score(c, i+1); err != nil {
				return BenchmarkReport{}, err
			}
		}
	} else {
		dataset = "labeled_jsonl"
		scanner := bufio.NewScanner(r)
		scanner.Buffer(nil, 1<<20)
		for line := 1; scanner.Scan(); line++ {
			row := bytes.TrimSpace(scanner.Bytes())
			if len(row) == 0 {
				continue
			}
			var c BenchmarkCase
			if !utf8.Valid(row) || json.Unmarshal(row, &c) != nil {
				return BenchmarkReport{}, fmt.Errorf("line %d: invalid feedback JSON", line)
			}
			if err := score(c, line); err != nil {
				return BenchmarkReport{}, err
			}
		}
		if err := scanner.Err(); err != nil {
			return BenchmarkReport{}, err
		}
		if len(seen) == 0 {
			return BenchmarkReport{}, errors.New("no labeled feedback cases")
		}
	}
	for _, m := range metrics {
		if m.Predicted > 0 {
			p := float64(m.TruePositives) / float64(m.Predicted)
			m.Precision = &p
		}
		if m.Actual > 0 {
			rc := float64(m.TruePositives) / float64(m.Actual)
			m.Recall = &rc
		}
	}
	return BenchmarkReport{
		Classifier: "offline_heuristic",
		Dataset:    dataset,
		Total:      len(seen),
		Categories: metrics,
	}, nil
}

type ReflectionRef struct {
	Turn      string    `json:"turn_id"`
	EventID   string    `json:"event_id"`
	Timestamp time.Time `json:"timestamp"`
}

type ReflectionPair struct {
	Source   string        `json:"source"`
	Session  string        `json:"session_id"`
	Reply    ReflectionRef `json:"reply"`
	Request  ReflectionRef `json:"request"`
	Decision string        `json:"possible_decision,omitempty"`
}

type ReflectionPrompt struct {
	Question   string          `json:"question"`
	Experiment string          `json:"experiment"`
	Pairs      int             `json:"pairs"`
	First      ReflectionPair  `json:"first"`
	Latest     *ReflectionPair `json:"latest,omitempty"`
}

type ReflectionReport struct {
	Project string                       `json:"project_id"`
	Source  string                       `json:"source,omitempty"`
	From    string                       `json:"from,omitempty"`
	Until   string                       `json:"until,omitempty"`
	Prompts map[string]*ReflectionPrompt `json:"prompts"`
	Notice  string                       `json:"notice"`
}

// ReflectProject builds private, excerpt-free collaboration reflection prompts
// and decision-contrast pairs across a project's conversation history.
func ReflectProject(project string, events []core.Event, source string, from, until time.Time) (ReflectionReport, error) {
	if !from.IsZero() && !until.IsZero() && !from.Before(until) {
		return ReflectionReport{}, errors.New("from timestamp must precede until")
	}
	rep := ReflectionReport{
		Project: project,
		Source:  source,
		Prompts: map[string]*ReflectionPrompt{},
		Notice:  "Private joint retrospective. Offline estimates for discussion only; not verified observations, personal scores, or rules. Inspect paired turns with 'retrospect query --turn'.",
	}
	if !from.IsZero() {
		rep.From = from.UTC().Format(time.RFC3339)
	}
	if !until.IsZero() {
		rep.Until = until.UTC().Format(time.RFC3339)
	}

	lastReply := map[[2]string]core.Event{}
	decisions := map[string]ReflectionPair{}

	record := func(key, question, experiment string, pair ReflectionPair) {
		p := rep.Prompts[key]
		if p == nil {
			rep.Prompts[key] = &ReflectionPrompt{Question: question, Experiment: experiment, Pairs: 1, First: pair}
			return
		}
		p.Pairs++
		p.Latest = &pair
	}

	for _, e := range events {
		if e.Origin == core.OriginUsage || (source != "" && e.Source != source) || !inWindow(e.Time, from, until) {
			continue
		}
		sk := [2]string{e.Source, e.Session}
		if e.Origin == core.OriginAgent {
			lastReply[sk] = e
			continue
		}
		// Consume even a synthetic/system user row; never bridge an older reply across it.
		prev, ok := lastReply[sk]
		delete(lastReply, sk)
		if !ok || e.Origin != core.OriginHuman {
			continue
		}
		hint := core.ReviewFeedback(prev.Content, e.Content)
		pair := ReflectionPair{
			Source:   e.Source,
			Session:  e.Session,
			Decision: hint.Decision,
			Reply:    ReflectionRef{Turn: prev.Turn, EventID: prev.ID, Timestamp: prev.Time},
			Request:  ReflectionRef{Turn: e.Turn, EventID: e.ID, Timestamp: e.Time},
		}
		topic := hint.Topic
		if topic == "" {
			topic = "general"
		}
		switch {
		case hint.Approval:
			record("neutral_approval", "Was this just permission to proceed?", "Ask which concrete result worked before reusing the approach.", pair)
		case hint.Constraint:
			record("late_constraint/"+topic, "Did a constraint surface after a reported change, or was it already known?", "Before the next edit, list contracts to preserve or retire together; check the list against the final request.", pair)
		case hint.Outcome == core.OutcomeOK:
			record("positive_confirmation/"+topic, "Which practice helped, and when would it help again?", "Repeat the specific step on one comparable task and ask whether the same invariant held.", pair)
		case hint.Outcome == core.OutcomeViolation:
			record("possible_correction/"+topic, "Was the change a correction or a newly stated constraint?", "Agree on one acceptance example before editing and compare the result with it together.", pair)
		case hint.Outcome == core.OutcomeException:
			record("possible_exception/"+topic, "What made this case different?", "Write down the boundary condition and try a contrasting example without it.", pair)
		case hint.Outcome == core.OutcomeUncertain:
			record("uncertain", "What was the intended feedback?", "Ask whether the last change should be kept, revised, or treated as a one-off.", pair)
		}
		if hint.Topic != "" && hint.Decision != "" {
			old, seen := decisions[hint.Topic]
			if seen && old.Decision != hint.Decision && old.Request.Timestamp.Before(e.Time) {
				rep.Prompts["decision_contrast/"+topic] = &ReflectionPrompt{
					Question:   "Did the decision change over time, or were these different constraints?",
					Experiment: "Compare the two cases together and name one condition that would reverse the choice next time.",
					Pairs:      2,
					First:      old,
					Latest:     &pair,
				}
			}
			decisions[hint.Topic] = pair
		}
	}
	return rep, nil
}
