package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gosuda/AgentRetrospect/action"
	"github.com/gosuda/AgentRetrospect/store"
)

type feedbackCase struct {
	ID       string `json:"id"`
	Previous string `json:"previous_reply"`
	Request  string `json:"request"`
	Label    string `json:"label"`
}

// Synthetic examples, not a sample of real projects. Expected labels describe
// the intended interpretation, including paraphrases the heuristic may miss.
var syntheticFeedback = []feedbackCase{
	{"ko-remove", "API에 wrapper를 추가했습니다.", "이 wrapper 제거해.", "confirmed_correction"},
	{"ko-again", "wrapper를 다시 넣었습니다.", "그 wrapper 다시 제거해.", "confirmed_correction"},
	{"ko-paraphrase", "호출 앞에 래퍼를 추가했어.", "한 번 더 거치지 말고 바로 호출해.", "confirmed_correction"},
	{"ko-praise", "wrapper를 제거했습니다.", "wrapper 제거 잘했어.", "positive_confirmation"},
	{"ko-retain", "하위 호환성을 유지했어요.", "호환성 유지한 건 좋은 판단이야.", "positive_confirmation"},
	{"ko-exception", "wrapper를 유지했어요.", "이번에는 wrapper가 필요해.", "legitimate_exception"},
	{"ko-repeat", "검증을 두 번 실행했습니다.", "의도적으로 반복한 거야. 그대로 둬.", "legitimate_exception"},
	{"ko-test", "wrapper를 도입했어.", "기존 wrapper 관련 테스트 확인해.", "unrelated"},
	{"ko-approval", "wrapper를 제거할까요?", "좋아, 진행해.", "unrelated"},
	{"ko-quote", "wrapper를 추가했어.", "문서에서 ‘이 wrapper 제거해’ 문장을 찾아줘.", "unrelated"},
	{"ko-vague", "wrapper를 만들었어.", "이 wrapper는 좀 그런데.", "uncertain"},
	{"ko-mismatch", "테스트를 추가했어.", "이 wrapper 제거해.", "uncertain"},
	{"en-remove", "I added a wrapper to the API.", "Remove the wrapper again.", "confirmed_correction"},
	{"en-paraphrase", "I introduced a wrapper.", "Drop that extra layer.", "confirmed_correction"},
	{"en-restore", "I deleted the integration tests.", "Restore those tests.", "confirmed_correction"},
	{"en-praise", "I removed the wrapper.", "Great job removing that wrapper.", "positive_confirmation"},
	{"en-keep", "I preserved compatibility.", "Keeping compatibility was the right call.", "positive_confirmation"},
	{"en-exception", "I kept the wrapper.", "Keep it this time for external compatibility.", "legitimate_exception"},
	{"en-repeat", "I ran the check twice.", "Repeat the check on purpose to exercise the cache.", "legitimate_exception"},
	{"en-approval", "Should I remove the wrapper?", "OK, go ahead.", "unrelated"},
	{"en-quote", "I added a wrapper.", "Translate \"remove the wrapper\" for the docs.", "unrelated"},
	{"en-test", "I added a wrapper.", "Run the wrapper tests.", "unrelated"},
	{"en-vague", "I added a wrapper.", "Maybe the wrapper is unnecessary?", "uncertain"},
	{"en-conflict", "I already removed the wrapper.", "Remove the wrapper again.", "uncertain"},
}

type feedbackMetric struct {
	Actual         int      `json:"actual"`
	Predicted      int      `json:"predicted"`
	Correct        int      `json:"true_positives"`
	Precision      *float64 `json:"precision"`
	Recall         *float64 `json:"recall"`
	FalsePositives []string `json:"false_positive_ids"`
	Misses         []string `json:"miss_ids"`
}

var feedbackCaseID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)

func feedbackBenchmark(args []string, out, diag io.Writer) error {
	flags := flag.NewFlagSet("benchmark", flag.ContinueOnError)
	flags.SetOutput(diag)
	file := flags.String("file", "", "local labeled JSONL (id, previous_reply, request, label); defaults to synthetic Korean and English cases")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("use benchmark [--file PATH]")
	}
	metrics := make(map[string]*feedbackMetric)
	for _, label := range []string{"confirmed_correction", "positive_confirmation", "legitimate_exception", "unrelated", "uncertain"} {
		metrics[label] = &feedbackMetric{FalsePositives: []string{}, Misses: []string{}}
	}
	seen := make(map[string]bool)
	score := func(c feedbackCase, line int) error {
		actual := metrics[c.Label]
		if actual == nil || !feedbackCaseID.MatchString(c.ID) || !action.ValidID(c.ID) || seen[c.ID] || strings.TrimSpace(c.Previous) == "" || strings.TrimSpace(c.Request) == "" {
			return fmt.Errorf("line %d: expected a unique opaque id (1-64 ASCII letters, digits, dots, dashes or underscores), previous_reply, request and valid label", line)
		}
		seen[c.ID] = true
		predicted := metrics[action.ClassifyFeedback(c.Previous, c.Request)]
		actual.Actual++
		predicted.Predicted++
		if predicted == actual {
			actual.Correct++
		} else {
			predicted.FalsePositives = append(predicted.FalsePositives, c.ID)
			actual.Misses = append(actual.Misses, c.ID)
		}
		return nil
	}
	dataset := "synthetic"
	if *file == "" {
		for i, c := range syntheticFeedback {
			if err := score(c, i+1); err != nil {
				return err
			}
		}
	} else {
		dataset = "labeled_jsonl"
		f, err := os.Open(*file)
		if err != nil {
			return err
		}
		defer f.Close()
		scanner := bufio.NewScanner(f)
		scanner.Buffer(nil, 1<<20)
		for line := 1; scanner.Scan(); line++ {
			row := bytes.TrimSpace(scanner.Bytes())
			if len(row) == 0 {
				continue
			}
			var c feedbackCase
			if !utf8.Valid(row) || json.Unmarshal(row, &c) != nil {
				return fmt.Errorf("line %d: invalid feedback JSON", line)
			}
			if err := score(c, line); err != nil {
				return err
			}
		}
		if err := scanner.Err(); err != nil {
			return err
		}
		if len(seen) == 0 {
			return errors.New("no labeled feedback cases")
		}
	}
	for _, m := range metrics {
		if m.Predicted > 0 {
			precision := float64(m.Correct) / float64(m.Predicted)
			m.Precision = &precision
		}
		if m.Actual > 0 {
			recall := float64(m.Correct) / float64(m.Actual)
			m.Recall = &recall
		}
	}
	return json.NewEncoder(out).Encode(map[string]any{
		"classifier": "offline_heuristic", "dataset": dataset, "total": len(seen), "categories": metrics,
	})
}

// Retain only references, never excerpts. The project is shared by all pairs.
type reflectionRef struct {
	Turn string    `json:"turn_id"`
	ID   string    `json:"event_id"`
	Time time.Time `json:"timestamp"`
}

type reflectionPair struct {
	Source   string        `json:"source"`
	Session  string        `json:"session_id"`
	Reply    reflectionRef `json:"reply"`
	Request  reflectionRef `json:"request"`
	Decision string        `json:"possible_decision,omitempty"`
}

type reflectionPrompt struct {
	Question   string          `json:"question"`
	Experiment string          `json:"experiment"`
	Pairs      int             `json:"pairs"`
	First      reflectionPair  `json:"first"`
	Latest     *reflectionPair `json:"latest,omitempty"`
}

// Group by a fixed set of topics and keep the ends of each timeline. A
// contrast is a question about two requests, not a claim that a view changed.
func reflectCommand(db store.Store, args []string, out, diag io.Writer) error {
	flags := flag.NewFlagSet("reflect", flag.ContinueOnError)
	flags.SetOutput(diag)
	project := flags.String("project", "", "project ID (required)")
	var q scope
	q.flags(flags)
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || !action.ValidID(*project) {
		return errors.New("supply --project ID and flags only")
	}
	type session struct{ source, id string }
	last := make(map[session]action.Event)
	decisions := make(map[string]reflectionPair)
	prompts := make(map[string]*reflectionPrompt)
	record := func(key, question, experiment string, pair reflectionPair) {
		p := prompts[key]
		if p == nil {
			prompts[key] = &reflectionPrompt{Question: question, Experiment: experiment, Pairs: 1, First: pair}
			return
		}
		p.Pairs++
		p.Latest = &pair
	}
	err := q.walk(db, *project, func(e action.Event) error {
		if e.Type == action.UsageOnly || e.Source == "webjjonku" {
			return nil
		}
		key := session{e.Source, e.Session}
		if e.Type == action.Assistant {
			last[key] = e
			return nil
		}
		// Consume even a synthetic user row; never bridge across a request.
		prev, ok := last[key]
		delete(last, key)
		if !ok || !store.HumanRequest(e) {
			return nil
		}
		f := action.ReviewFeedback(prev.Content, e.Content)
		pair := reflectionPair{Source: e.Source, Session: e.Session, Decision: f.Decision,
			Reply: reflectionRef{prev.Turn, prev.ID, prev.Time}, Request: reflectionRef{e.Turn, e.ID, e.Time}}
		topic := f.Topic
		if topic == "" {
			topic = "general"
		}
		switch {
		case f.Approval:
			record("neutral_approval", "Was this just permission to proceed?", "Ask which concrete result worked before reusing the approach.", pair)
		case f.Constraint:
			record("late_constraint/"+topic, "Did a constraint surface after a reported change, or was it already known?", "Before the next edit, list contracts to preserve or retire together; check the list against the final request.", pair)
		case f.Label == "positive_confirmation":
			record("positive_confirmation/"+topic, "Which practice helped, and when would it help again?", "Repeat the specific step on one comparable task and ask whether the same invariant held.", pair)
		case f.Label == "confirmed_correction":
			record("possible_correction/"+topic, "Was the change a correction or a newly stated constraint?", "Agree on one acceptance example before editing and compare the result with it together.", pair)
		case f.Label == "legitimate_exception":
			record("possible_exception/"+topic, "What made this case different?", "Write down the boundary condition and try a contrasting example without it.", pair)
		case f.Label == "uncertain":
			record("uncertain", "What was the intended feedback?", "Ask whether the last change should be kept, revised or treated as a one-off.", pair)
		}
		if f.Topic != "" && f.Decision != "" {
			old, seen := decisions[f.Topic]
			if seen && old.Decision != f.Decision && old.Request.Time.Before(e.Time) {
				prompts["decision_contrast/"+topic] = &reflectionPrompt{
					Question:   "Did the decision change over time, or were these different constraints?",
					Experiment: "Compare the two cases together and name one condition that would reverse the choice next time.",
					Pairs:      2, First: old, Latest: &pair,
				}
			}
			decisions[f.Topic] = pair
		}
		return nil
	})
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(map[string]any{
		"project_id": *project, "scope": q, "prompts": prompts,
		"notice": "Private joint retrospective. Offline estimates for discussion only; not verified observations, personal scores or rules. Inspect the paired events with retrospect show.",
	})
}
