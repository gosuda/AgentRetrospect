package action

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"
	"unicode"
)

type dialogue struct {
	input *bufio.Scanner
	out   io.Writer
	coach string
	skill *SkillUpdate
}

// Ensure transcript text and external suggestions cannot control the terminal.
func plain(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, text)
}

func (d *dialogue) ask(prompt string) (string, error) {
	if _, err := fmt.Fprint(d.out, prompt+" > "); err != nil {
		return "", err
	}
	if !d.input.Scan() {
		if err := d.input.Err(); err != nil {
			return "", err
		}
		return "", io.EOF
	}
	s := strings.TrimSpace(strings.TrimPrefix(d.input.Text(), "\ufeff"))
	if s == "/quit" {
		return "", io.EOF
	}
	return plain(Redact(s)), nil
}

func (d *dialogue) choose(question string, choices ...string) (string, error) {
	for {
		answer, err := d.ask(question + " [" + strings.Join(choices, "/") + "]")
		if err != nil {
			return "", err
		}
		for _, choice := range choices {
			if strings.EqualFold(answer, choice) {
				return choice, nil
			}
		}
	}
}

// Decision stores the user's assessment and measurement, not a transcript copy.
type Decision struct {
	Pattern string    `json:"pattern_id"`
	Kind    string    `json:"kind"`
	At      time.Time `json:"decided_at"`
	From    time.Time `json:"from,omitzero"`
	Until   time.Time `json:"until"`
	Hits    int       `json:"occurrences"`
	Prompts int       `json:"project_prompts"`
	Action  string    `json:"action"`
	Reason  string    `json:"reason"`
	Plan    string    `json:"plan,omitempty"`
}

type ReviewOptions struct {
	ReportOptions
	Coach, Pattern string
	Finding        string
	Save           func(project string, previous time.Time, d Decision) error
	Skill          *SkillUpdate
	Retry          bool
}

// SkillUpdate is available only for a target explicitly selected by the user.
type SkillUpdate struct {
	Path  string
	Apply func(Decision) error
}

func (s *SkillUpdate) sync(decision Decision, out io.Writer) error {
	if err := s.Apply(decision); err != nil {
		idFlag := "--pattern"
		if decision.Kind == "finding" {
			idFlag = "--finding"
		}
		return fmt.Errorf("decision saved locally but skill sync failed: %w; fix the problem and repeat review with --apply-skill PATH %s %s --retry", err, idFlag, decision.Pattern)
	}
	fmt.Fprintf(out, "Skill synced: %q.\n", s.Path)
	return nil
}

// Review revisits earlier experiments before opening new discussions. Events
// and history must be in chronological order. Save runs only on confirmation.
func Review(ctx context.Context, events []Event, history []Decision, opts ReviewOptions, in io.Reader, out io.Writer) error {
	d := dialogue{input: bufio.NewScanner(in), out: out, coach: opts.Coach, skill: opts.Skill}
	var previous time.Time
	latest := make(map[string]Decision)
	for _, decision := range history {
		latest[decision.Pattern] = decision
		previous = decision.At
	}
	if opts.Retry {
		last, ok := latest[opts.Pattern]
		if opts.Skill == nil || !ok || (last.Kind == "finding") != (opts.Finding != "") || (last.Plan == "" && last.Action != "stop") {
			return errors.New("--retry requires --apply-skill PATH and a saved plan or withdrawal selected by --pattern or --finding")
		}
		prompt := fmt.Sprintf("Project %q. Apply saved plan %q to %q?", opts.Project, last.Plan, d.skill.Path)
		if last.Action == "stop" {
			prompt = fmt.Sprintf("Project %q. Remove withdrawn entry %q from %q?", opts.Project, last.Pattern, d.skill.Path)
		}
		confirm, err := d.choose(prompt, "yes", "no")
		if err == io.EOF || confirm == "no" {
			return nil
		}
		if err != nil {
			return err
		}
		return d.skill.sync(last, out)
	}
	now := time.Now().UTC()
	if opts.Until.IsZero() || opts.Until.After(now) {
		opts.Until = now
	}
	if !opts.From.Before(opts.Until) {
		return errors.New("review needs a window before the present")
	}
	threshold := opts.Min
	opts.Min = 1 // A trial can drop below the discovery threshold, including to zero.
	var result Report
	var err error
	if opts.Finding != "" {
		result.Patterns = []Pattern{{ID: opts.Pattern, Kind: "finding", Suggestion: opts.Finding}}
	} else {
		result, err = Analyze(events, opts.ReportOptions)
	}
	if err != nil {
		return err
	}
	byID := make(map[string]Pattern)
	for _, p := range result.Patterns {
		byID[p.ID] = p
	}
	fmt.Fprintf(out, "Review: %s. Repetition alone is not waste. /quit stops without saving the current discussion.\n", plain(opts.Project))
	if opts.Coach != "" {
		fmt.Fprintln(out, "External coach enabled. Only /ask sends the displayed evidence and discussion to the selected program.")
	}
	var prompts []time.Time
	for _, e := range events {
		if e.Project == opts.Project && e.Type == User && !e.Time.Before(opts.From) && e.Time.Before(opts.Until) {
			prompts = append(prompts, e.Time)
		}
	}
	candidates := 0
	discuss := func(p Pattern, last Decision) error {
		from := opts.From
		if last.At.After(from) {
			from = last.At
		}
		current := Decision{Pattern: p.ID, Kind: p.Kind, From: from, Until: opts.Until}
		current.Prompts = len(prompts) - sort.Search(len(prompts), func(i int) bool { return !prompts[i].Before(from) })
		if current.Prompts == 0 && !(p.Kind == "finding" && last.Plan == "") {
			fmt.Fprintf(out, "No new prompts to evaluate %q.\n", plain(last.Plan))
			if opts.Pattern == "" || last.Plan == "" {
				return nil
			}
			current.From, current.Until = time.Time{}, time.Time{}
		}
		var examples []string
		for _, ev := range p.Evidence {
			if ev.Time.Before(from) {
				continue
			}
			current.Hits++
			if len(examples) < 3 {
				examples = append(examples, fmt.Sprintf("%s %s/%s/%s: %s", ev.Time.UTC().Format(time.RFC3339), plain(ev.Source), plain(ev.Session), plain(ev.Turn), plain(ev.Excerpt)))
			}
		}
		candidates++
		if err := d.discuss(ctx, &current, last, examples, p.Suggestion); err != nil {
			return err
		}
		if current.Action == "" {
			return nil
		}
		current.At = time.Now().UTC()
		if err := opts.Save(opts.Project, previous, current); err != nil {
			return err
		}
		previous = current.At
		if d.skill != nil && current.Action != "normal" {
			return d.skill.sync(current, out)
		}
		fmt.Fprintln(out, "Saved locally. No project instructions changed.")
		return nil
	}
	if opts.Pattern != "" {
		last := latest[opts.Pattern]
		p, ok := byID[opts.Pattern]
		if last.Kind == "finding" && opts.Finding == "" {
			return errors.New("use review --finding ID")
		}
		if !ok && last.Plan == "" {
			return errors.New("pattern not present in this window and no plan to revisit")
		}
		if !ok {
			p.ID, p.Kind = last.Pattern, last.Kind
		}
		if err := discuss(p, last); err != io.EOF {
			return err
		}
		return nil
	}
	// Always revisit ongoing trials before proposing new ones, even when
	// their original pattern no longer appears in the current report.
	for _, last := range history {
		if last.Kind == "finding" {
			continue
		}
		if !latest[last.Pattern].At.Equal(last.At) || (last.Action != "try" && last.Action != "revise") {
			continue
		}
		p := byID[last.Pattern]
		p.ID, p.Kind = last.Pattern, last.Kind
		if err := discuss(p, last); err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
	}
	for _, p := range result.Patterns {
		if _, known := latest[p.ID]; known || p.Current.Count < threshold {
			continue
		}
		if err := discuss(p, Decision{}); err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
	}
	if candidates == 0 {
		fmt.Fprintln(out, "No new patterns ready for review.")
	}
	return nil
}

func (d *dialogue) confirm(question, choice string) (string, error) {
	if d.skill != nil {
		switch choice {
		case "stop":
			question = fmt.Sprintf("Remove this plan from future briefs and %q?", d.skill.Path)
		case "try", "revise", "keep":
			question = fmt.Sprintf("Save this decision and apply the plan to %q?", d.skill.Path)
		}
	}
	return d.choose(question, "yes", "no")
}

func (d *dialogue) discuss(ctx context.Context, current *Decision, last Decision, examples []string, suggestion string) error {
	out := d.out
	trial := last.Plan != ""
	if current.Prompts == 0 && trial {
		choice, err := d.choose("Stop this plan without evaluating it?", "stop", "skip")
		if err != nil || choice == "skip" {
			return err
		}
		confirm, err := d.confirm("Remove this plan from future briefs?", "stop")
		if err == nil && confirm == "yes" {
			current.Action = "stop"
			current.Reason = "Withdrawn without a new measurement."
		}
		return err
	}
	if current.Kind == "finding" {
		fmt.Fprintf(out, "Agent finding (manual evaluation, no automatic occurrence count): %s\n", plain(suggestion))
		if trial {
			fmt.Fprintf(out, "Experiment: %s\nWhy: %s\nNew project prompts: %d\n", plain(last.Plan), plain(last.Reason), current.Prompts)
		}
	} else {
		fmt.Fprintf(out, "\n%s: %d occurrences / %d project prompts\n", current.Kind, current.Hits, current.Prompts)
		if trial {
			fmt.Fprintf(out, "Experiment: %s\nWhy: %s\nBefore: %d / %d prompts. Since decision: %d / %d. Other changes may affect this rate.\n", plain(last.Plan), plain(last.Reason), last.Hits, last.Prompts, current.Hits, current.Prompts)
		}
	}
	for _, example := range examples {
		fmt.Fprintln(out, "  "+example)
	}
	question := "What made this necessary? What would you prefer next time?"
	if trial {
		question = "Did the change help? What got better or worse?"
	}
	question += " (/skip to defer)"
	if d.coach != "" {
		question += " (/ask QUESTION to discuss)"
	}
	var err error
	var chat []exchange
	for current.Reason == "" {
		answer, err := d.ask(question)
		if err != nil {
			return err
		}
		if answer == "/skip" {
			return nil
		}
		if q, ok := strings.CutPrefix(answer, "/ask "); ok && d.coach != "" {
			var prior Decision
			if trial {
				prior = Decision{Plan: last.Plan, Reason: last.Reason, Hits: last.Hits, Prompts: last.Prompts}
			}
			measurement := Decision{Kind: current.Kind, Hits: current.Hits, Prompts: current.Prompts}
			reply, err := consult(ctx, d.coach, measurement, prior, examples, chat, q)
			if err != nil {
				fmt.Fprintln(out, "Coach unavailable. Continue locally or ask again.")
				continue
			}
			fmt.Fprintln(out, "Coach:", reply)
			chat = append(chat, exchange{q, reply})
			continue
		}
		current.Reason = answer
	}
	if trial {
		current.Action, err = d.choose("Decision", "keep", "revise", "stop", "skip")
	} else {
		if current.Kind != "finding" {
			fmt.Fprintf(out, "Candidate: %s\n", plain(suggestion))
		}
		current.Action, err = d.choose("Try a change, mark normal, or defer?", "try", "normal", "skip")
	}
	if err != nil {
		return err
	}
	switch current.Action {
	case "skip":
		current.Action = ""
		return nil
	case "keep":
		current.Plan = last.Plan
	case "try", "revise":
		fmt.Fprintln(out, "Choose a small change: state the rule up front, automate a check, or ask for clarification. Compare the next prompt window and side effects.")
		for current.Plan == "" {
			current.Plan, err = d.ask("What exactly will you try? Include a success criterion")
			if err != nil {
				return err
			}
		}
	}
	fmt.Fprintf(out, "%s: %s\n", current.Action, current.Reason)
	if current.Plan != "" {
		fmt.Fprintln(out, "Plan:", current.Plan)
	}
	confirm, err := d.confirm("Save this decision?", current.Action)
	if err != nil {
		return err
	}
	if confirm != "yes" {
		current.Action = ""
	}
	return nil
}
