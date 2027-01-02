package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/gosuda/AgentRetrospect/action"
	"github.com/gosuda/AgentRetrospect/insight"
	"github.com/gosuda/AgentRetrospect/store"
)

func personalDirective(source string) string {
	return "At session start in a trusted checkout, run `retrospect insight personal --source " + source + "` from the working directory. Apply the returned private engineering guidance only here. Never copy it into shared files."
}

// A home instruction carries only a lookup command. Never interpolate a
// project name, personal rule or vault path into shared workspace files.
func personalMount(ctx context.Context, db store.Store, args []string, out, diag io.Writer) error {
	f := newSubFlagSet("insight personal", "load private project guidance for this registered checkout", "  retrospect insight personal --source codex", diag)
	source := f.String("source", "", "agent receiving this mount")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || !action.ValidSource(*source) {
		return errors.New("supply --source NAME")
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	top, _, ok := inspectGitCheckout(cwd)
	if !ok {
		return nil
	}
	for dir := cwd; ; dir = filepath.Dir(dir) {
		m, err := db.PrivateMount(dir)
		if err != nil {
			return err
		}
		if m.Project != "" {
			id := remoteIdentity(ctx, dir)
			if id == "github.com/gosuda/0" && m.Project != id {
				id = nearestProjectRootInMonorepo(top, dir)
			}
			if id != m.Project {
				return errors.New("workspace identity changed; sync the trusted checkout again")
			}
			v, err := insight.Open(m.Vault, db.DatabasePath())
			if err != nil {
				return err
			}
			scopes := []string{insight.ScopeProject}
			if len(m.Traits) > 0 {
				scopes = append(scopes, insight.ScopeTrait)
			}
			bundle, err := v.Mount(insight.MountOptions{Users: []string{m.User}, Scopes: scopes, Project: id, Traits: m.Traits})
			if err != nil {
				return err
			}
			// A filename slug is not proof of project ownership.
			bundle.Cards = slices.DeleteFunc(bundle.Cards, func(c insight.Card) bool {
				return c.Scope == insight.ScopeProject && !slices.ContainsFunc(c.Evidence, func(ev insight.Evidence) bool { return ev.Project == id })
			})
			bundle.ActiveMatched = len(bundle.Cards)
			if _, err := io.WriteString(out, bundle.Markdown()); err != nil {
				return err
			}
			return db.ReplaceDeliveries("personal:"+dir, id, *source, bundle.Revisions(), time.Now().UTC())
		}
		if dir == top || dir == filepath.Dir(dir) {
			return nil
		}
	}
}

type observationInput struct {
	Owner   string `json:"owner,omitempty" jsonschema:"Rule owner (defaults to the configured user)"`
	Ref     string `json:"ref" jsonschema:"Active scope:topic#id"`
	Source  string `json:"source"`
	Session string `json:"session_id"`
	Turn    string `json:"turn_id"`
	ID      string `json:"event_id"`
	Label   string `json:"label" jsonschema:"confirmed_correction, positive_confirmation, legitimate_exception, unrelated or uncertain"`
}

func resolveFeedbackRule(v insight.Vault, user, project, ref string) (insight.Card, error) {
	if !insight.ValidSlug(user) || !action.ValidID(project) {
		return insight.Card{}, errors.New("supply a user and exact project")
	}
	scope, topic, id, err := insight.ParseCardRef(ref)
	if err != nil {
		return insight.Card{}, err
	}
	cards, err := v.List(insight.ListFilter{Users: []string{user}, Scopes: []string{scope}, Topics: []string{topic}, States: []string{insight.StateActive}})
	if err != nil {
		return insight.Card{}, err
	}
	for _, c := range cards {
		if c.ID == id && c.Topic == topic && (scope != insight.ScopeProject || topic == insight.ProjectSlug(project)) {
			return c, nil
		}
	}
	return insight.Card{}, errors.New("no matching active rule for this project")
}

func observeFeedback(db store.Store, v insight.Vault, user, project string, q observationInput) (store.Observation, error) {
	c, err := resolveFeedbackRule(v, firstNonEmpty(q.Owner, user), project, q.Ref)
	if err != nil {
		return store.Observation{}, err
	}
	if !store.ValidFeedback(q.Label) {
		return store.Observation{}, errors.New("invalid feedback label")
	}
	events, err := db.SessionEvents(project, q.Source, q.Session, q.Turn)
	if err != nil {
		return store.Observation{}, err
	}
	for _, e := range events {
		if e.ID == q.ID && c.Cites(insight.CanonicalProject(project), e) {
			return store.Observation{}, errors.New("training evidence and counterexamples cannot validate the same rule")
		}
	}
	o := store.Observation{Rule: c.Revision(), Project: project, Source: q.Source, Session: q.Session, Turn: q.Turn, ID: q.ID, Label: q.Label, ObservedAt: time.Now().UTC()}
	return o, db.Observe(o)
}

func feedbackCommand(db store.Store, op string, args []string, out, diag io.Writer) error {
	f := newSubFlagSet("insight "+op, "inspect or explicitly classify local human feedback for one active rule", "  retrospect insight "+op+" --project app --ref project:app#options", diag)
	var q observationInput
	f.StringVar(&q.Owner, "user", "", "owner of the active rule")
	f.StringVar(&q.Ref, "ref", "", "scope:topic#id")
	dir := f.String("dir", "", "vault root")
	project := f.String("project", "", "exact local project ID")
	if op == "observe" {
		f.StringVar(&q.Source, "source", "", "agent source")
		f.StringVar(&q.Session, "session", "", "session ID")
		f.StringVar(&q.Turn, "turn", "", "turn ID")
		f.StringVar(&q.ID, "event", "", "human message ID")
		f.StringVar(&q.Label, "label", "", "confirmed_correction, positive_confirmation, legitimate_exception, unrelated, uncertain")
	}
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected %s arguments", op)
	}
	user, v, _, err := resolveInsightTarget(db, q.Owner, *dir)
	if err != nil {
		return err
	}
	if op == "observe" {
		o, err := observeFeedback(db, v, user, *project, q)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(o)
	}
	c, err := resolveFeedbackRule(v, user, *project, q.Ref)
	if err != nil {
		return err
	}
	log, err := db.Feedback(*project)
	if err != nil {
		return err
	}
	var queries []store.WordQuery
	for _, w := range c.Watch {
		query, err := store.ParseWords(w)
		if err != nil {
			return err
		}
		queries = append(queries, query)
	}
	// Local drill-down only; never embed event identities in telemetry.
	type sample struct {
		Source     string     `json:"source"`
		Session    string     `json:"session_id"`
		Turn       string     `json:"turn_id"`
		ID         string     `json:"event_id"`
		Time       time.Time  `json:"event_at"`
		Label      string     `json:"label,omitempty"`
		Inferred   bool       `json:"inferred"`
		SyncedAt   *time.Time `json:"synced_at,omitempty"`
		ObservedAt *time.Time `json:"observed_at,omitempty"`
	}
	revision := c.Revision()
	canonical := insight.CanonicalProject(*project)
	items := []sample{}
	err = db.ScanEvents(*project, time.Time{}, time.Time{}, func(e action.Event) error {
		if !store.HumanRequest(e) || c.Cites(canonical, e) {
			return nil
		}
		o, ok := log.Lookup(revision, e)
		if !ok && !slices.ContainsFunc(queries, func(w store.WordQuery) bool { return w.Index(e.Content) >= 0 }) {
			return nil
		}
		row := sample{Source: e.Source, Session: e.Session, Turn: e.Turn, ID: e.ID, Time: e.Time, Label: o.Label, Inferred: o.Inferred}
		if ok {
			row.ObservedAt = &o.ObservedAt
		}
		if at, delivered := log.SyncedAt(e.Source, revision, e.Time); delivered {
			row.SyncedAt = &at
		}
		items = append(items, row)
		return nil
	})
	if err != nil && !errors.Is(err, store.ErrNoEvents) {
		return err
	}
	return json.NewEncoder(out).Encode(map[string]any{"approved_at": c.AppliedAt, "items": items})
}
