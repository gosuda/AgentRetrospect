package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/gosuda/AgentRetrospect/action"
	"github.com/gosuda/AgentRetrospect/insight"
	"github.com/gosuda/AgentRetrospect/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const insightHelp = `retrospect insight: engineering judgment vault, host rule sync, and recurrence check

Subcommands:
  init        initialize user vault (<user>/{global,traits,projects,telemetry,.staging}) and save defaults
  list        list or search distilled insight cards across scopes and states
  mount       assemble active (non-mechanized) Markdown or JSON guidance (global + traits + project)
  upsert      add, update, or merge insight cards from JSON on stdin or --file
  review      inspect, accept, or drop staged candidate cards in .staging/
  sync        compile active rules into host rule files (excluding mechanized rules)
  personal    mount private project rules in a registered checkout
  feedback    inspect Watch candidates and actual delivery and observation times locally
  observe     explicitly classify a human evidence event for an active rule
  check       report confirmed and estimated feedback separately
  candidates  list project/trait/org rules confirmed across projects, sessions, or members
  promote     promote a rule across scopes (project -> trait -> global) or users (<member> -> gosuda)
  mechanize   graduate a rule to lint/test enforcement and retire it from prompt sync/mount
  telemetry   export privacy-safe session steering & recurrence counts to <user>/telemetry/<id>.json
  org-report  aggregate member telemetry and vault cards into an organization improvement report

Run 'retrospect insight <subcommand> --help' for options and examples.

Examples:
  retrospect insight init --user gosunuts --dir ./retrospect-insights
  retrospect insight upsert --project app --stage < batch.json
  retrospect insight review --user gosunuts --accept-all
  retrospect insight sync --user gosuda --user gosunuts --target ~/.gemini/config/rules/gosunuts-global.md
  retrospect insight check --project app
  retrospect insight telemetry --user gosunuts --project github.com/gosuda/portal-tunnel --snapshot 2027-w01
  retrospect insight org-report --org gosuda --format markdown
  retrospect insight promote --from-user gosunuts --to-user gosuda --from global:architecture#no-wrappers
  retrospect insight mechanize --ref global:architecture#no-wrappers --by "layer_dag_test.go"
`

type insightBatch struct {
	Items []insight.Card `json:"items"`
}

func resolveInsightTarget(db store.Store, flagUser, flagDir string) (user string, v insight.Vault, defaults store.InsightDefaults, err error) {
	defaults, err = db.GetInsightDefaults()
	if err != nil {
		return "", insight.Vault{}, defaults, err
	}
	user = firstNonEmpty(flagUser, os.Getenv("RETROSPECT_USER"), defaults.User)
	dir := firstNonEmpty(flagDir, os.Getenv("RETROSPECT_INSIGHTS_DIR"), defaults.Dir, db.DefaultInsightsDir())
	v, err = insight.Open(dir, db.DatabasePath())
	if err != nil {
		return "", insight.Vault{}, defaults, err
	}
	return user, v, defaults, nil
}

func firstNonEmpty(vals ...string) string {
	for _, s := range vals {
		if t := strings.TrimSpace(s); t != "" {
			return t
		}
	}
	return ""
}

type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}

func splitCSV(values []string) []string {
	var out []string
	for _, raw := range values {
		for _, p := range strings.Split(raw, ",") {
			if t := strings.TrimSpace(p); t != "" {
				out = append(out, t)
			}
		}
	}
	return out
}

func newSubFlagSet(name, summary, examples string, diag io.Writer) *flag.FlagSet {
	f := flag.NewFlagSet(name, flag.ContinueOnError)
	f.SetOutput(diag)
	f.Usage = func() {
		fmt.Fprintf(diag, "retrospect %s: %s\n\nOptions:\n", name, summary)
		f.PrintDefaults()
		if examples != "" {
			fmt.Fprintf(diag, "\nExamples:\n%s\n", examples)
		}
	}
	return f
}

func requireUser(user, exampleCmd string) error {
	if user != "" {
		return nil
	}
	return fmt.Errorf("no user specified; pass --user <handle> or set defaults:\n  %s\n  retrospect insight init --user gosunuts", exampleCmd)
}

func insightCommand(ctx context.Context, db store.Store, args []string, in io.Reader, out, diag io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		_, err := io.WriteString(out, insightHelp)
		return err
	}
	sub, subArgs := args[0], args[1:]
	switch sub {
	case "init":
		return insightInitCmd(db, subArgs, out, diag)
	case "list":
		return insightListCmd(db, subArgs, out, diag)
	case "mount":
		return insightMountCmd(db, subArgs, out, diag)
	case "upsert":
		return insightUpsertCmd(ctx, db, subArgs, in, out, diag)
	case "review":
		return insightReviewCmd(db, subArgs, out, diag)
	case "sync":
		return insightSyncCmd(db, subArgs, out, diag)
	case "personal":
		return personalMount(ctx, db, subArgs, out, diag)
	case "observe", "feedback":
		return feedbackCommand(db, sub, subArgs, out, diag)
	case "check":
		return insightCheckCmd(ctx, db, subArgs, out, diag)
	case "candidates":
		return insightCandidatesCmd(db, subArgs, out, diag)
	case "promote":
		return insightPromoteCmd(db, subArgs, out, diag)
	case "mechanize":
		return insightMechanizeCmd(db, subArgs, out, diag)
	case "telemetry":
		return insightTelemetryCmd(ctx, db, subArgs, out, diag)
	case "org-report":
		return insightOrgReportCmd(db, subArgs, out, diag)
	default:
		return fmt.Errorf("unknown insight subcommand %q; run 'retrospect insight --help'", sub)
	}
}

func buildStoreCanonicalMap(ctx context.Context, db store.Store) (map[string]string, error) {
	st, err := db.Status()
	if err != nil {
		return nil, err
	}
	resolver, err := newProjectResolver(db)
	if err != nil {
		return nil, err
	}
	for _, sess := range st.Sessions {
		if sess.Project != "" && !insight.IsScratchProject(sess.Project) {
			resolver.resolve(ctx, sess.Project)
		}
	}
	return resolver.cache, nil
}

func (r projectResolver) canonicalizeEvidence(ctx context.Context, refs []insight.Evidence) {
	for i := range refs {
		if refs[i].Project != "" {
			refs[i].Project = r.resolve(ctx, refs[i].Project)
		}
	}
}

func insightInitCmd(db store.Store, args []string, out, diag io.Writer) error {
	f := newSubFlagSet("insight init", "initialize a user insight vault and save local defaults",
		"  retrospect insight init --user gosunuts --dir ./retrospect-insights\n  retrospect insight init --user gosunuts --dir ./retrospect-insights --target ~/.gemini/config/rules/gosunuts-global.md", diag)
	userFlag := f.String("user", "", "user handle slug (required unless RETROSPECT_USER is set)")
	dirFlag := f.String("dir", "", "insights Git root directory (default: RETROSPECT_HOME/insights)")
	var targets multiFlag
	f.Var(&targets, "target", "optional default host rule file path(s) for 'retrospect insight sync'")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return errors.New("unexpected positional arguments; run 'retrospect insight init --help'")
	}
	user, v, _, err := resolveInsightTarget(db, *userFlag, *dirFlag)
	if err != nil {
		return err
	}
	if err := requireUser(user, "retrospect insight init --user gosunuts --dir ./retrospect-insights"); err != nil {
		return err
	}
	res, err := v.Init(user)
	if err != nil {
		return err
	}
	if err := db.SetInsightDefaults(store.InsightDefaults{
		User:        res.User,
		Dir:         res.InsightsDir,
		SyncTargets: splitCSV(targets),
	}); err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(res)
}

func insightListCmd(db store.Store, args []string, out, diag io.Writer) error {
	f := newSubFlagSet("insight list", "list or search distilled insight cards",
		"  retrospect insight list --user gosunuts\n  retrospect insight list --state active --scope global --format markdown\n  retrospect insight list --staged", diag)
	var users, scopes, topics, states multiFlag
	f.Var(&users, "user", "user handle(s), '*' selects all users")
	dirFlag := f.String("dir", "", "insights root directory")
	f.Var(&scopes, "scope", "global, trait, project")
	f.Var(&topics, "topic", "topic slug")
	f.Var(&states, "state", "active, mechanized, candidate")
	text := f.String("text", "", "case-insensitive substring filter")
	staged := f.Bool("staged", false, "read pending candidates from .staging/")
	format := f.String("format", "json", "json or markdown")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || (*format != "json" && *format != "markdown") {
		return errors.New("invalid arguments; run 'retrospect insight list --help'")
	}
	defUser, v, _, err := resolveInsightTarget(db, "", *dirFlag)
	if err != nil {
		return err
	}
	userList := splitCSV(users)
	if len(userList) == 1 && userList[0] == "*" {
		userList = nil
	} else if len(userList) == 0 && defUser != "" {
		userList = []string{defUser}
	}
	cards, err := v.List(insight.ListFilter{
		Users:  userList,
		Scopes: splitCSV(scopes),
		Topics: splitCSV(topics),
		States: splitCSV(states),
		Text:   *text,
		Staged: *staged,
	})
	if err != nil {
		return err
	}
	if *format == "markdown" {
		_, err := io.WriteString(out, insight.FormatCardsMarkdown(cards))
		return err
	}
	return json.NewEncoder(out).Encode(struct {
		Items []insight.Card `json:"items"`
	}{Items: cards})
}

func insightMountCmd(db store.Store, args []string, out, diag io.Writer) error {
	f := newSubFlagSet("insight mount", "compose active (non-mechanized) rules for agent prompt context",
		"  retrospect insight mount --user gosunuts --trait go-concurrency --project mpc-node\n  retrospect insight mount --max-cards 15 --format json", diag)
	var users, scopes, traits multiFlag
	f.Var(&users, "user", "user handle(s)")
	dirFlag := f.String("dir", "", "insights root directory")
	f.Var(&scopes, "scope", "optional scopes: global, trait, project")
	f.Var(&traits, "trait", "trait topic slug(s) (omit for all traits)")
	project := f.String("project", "", "optional project ID or slug")
	role := f.String("role", "", "prompt role: implementer (default) or verifier (context-isolated falsification probes)")
	source := f.String("source", "", "record implementer delivery for this agent and --project")
	maxCards := f.Int("max-cards", 0, "optional card limit (1-200)")
	format := f.String("format", "markdown", "markdown or json")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || (*format != "markdown" && *format != "json") {
		return errors.New("invalid arguments; run 'retrospect insight mount --help'")
	}
	defUser, v, _, err := resolveInsightTarget(db, "", *dirFlag)
	if err != nil {
		return err
	}
	userList := splitCSV(users)
	if len(userList) == 0 && defUser != "" {
		userList = []string{defUser}
	}
	if len(userList) == 0 {
		return requireUser("", "retrospect insight mount --user gosunuts")
	}
	bundle, err := v.Mount(insight.MountOptions{
		Users:    userList,
		Scopes:   splitCSV(scopes),
		Traits:   splitCSV(traits),
		Project:  *project,
		Role:     *role,
		MaxCards: *maxCards,
	})
	if err != nil {
		return err
	}
	if *source != "" && (!action.ValidSource(*source) || !action.ValidID(*project) || *role == insight.RoleVerifier) {
		return errors.New("--source requires an implementer mount and exact --project")
	}
	if *format == "json" {
		err = json.NewEncoder(out).Encode(bundle)
	} else {
		_, err = io.WriteString(out, bundle.Markdown())
	}
	if err == nil && *source != "" {
		err = db.ReplaceDeliveries("cli-mount", *project, *source, bundle.Revisions(), time.Now().UTC())
	}
	return err
}

func insightUpsertCmd(ctx context.Context, db store.Store, args []string, in io.Reader, out, diag io.Writer) error {
	f := newSubFlagSet("insight upsert", "create, update, or merge insight cards from JSON",
		"  retrospect insight upsert --project app --stage < batch.json\n  retrospect insight upsert --file cards.json --dry-run", diag)
	userFlag := f.String("user", "", "default user handle")
	dirFlag := f.String("dir", "", "insights root directory")
	projectFlag := f.String("project", "", "default project ID for evidence entries")
	fileFlag := f.String("file", "", "read JSON batch from file instead of stdin")
	stage := f.Bool("stage", false, "write candidates to .staging/ instead of live files")
	dryRun := f.Bool("dry-run", false, "validate evidence and preview compaction without writing files")
	allowExternal := f.Bool("allow-external-evidence", false, "skip local Pebble lookup for foreign evidence")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return errors.New("unexpected positional arguments; run 'retrospect insight upsert --help'")
	}
	user, v, _, err := resolveInsightTarget(db, *userFlag, *dirFlag)
	if err != nil {
		return err
	}
	if err := requireUser(user, "retrospect insight upsert --user gosunuts --project app --stage < batch.json"); err != nil {
		return err
	}

	reader := in
	if *fileFlag != "" {
		raw, err := os.ReadFile(*fileFlag)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	var batch insightBatch
	dec := json.NewDecoder(reader)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&batch); err != nil {
		return fmt.Errorf("expected JSON {\"items\":[...]} on stdin or --file: %w", err)
	}
	if dec.Decode(new(any)) != io.EOF {
		return errors.New("expected a single JSON batch object")
	}
	if len(batch.Items) == 0 {
		return errors.New("items array must contain at least one card")
	}

	policy := store.LiveJudgment
	if *stage {
		policy = store.StagedJudgment
	} else if *allowExternal {
		return errors.New("foreign evidence requires --stage and review before activation")
	}
	resolver, err := newProjectResolver(db)
	if err != nil {
		return err
	}
	for i := range batch.Items {
		if !*allowExternal {
			verifiedEv, verifiedCounter, err := verifyCardCitations(db, *projectFlag, policy, batch.Items[i].Evidence, batch.Items[i].Counterexamples)
			if err != nil {
				return fmt.Errorf("card %d (%s): %w", i+1, batch.Items[i].ID, err)
			}
			batch.Items[i].Evidence = verifiedEv
			batch.Items[i].Counterexamples = verifiedCounter
		} else if *projectFlag != "" {
			for j := range batch.Items[i].Evidence {
				if batch.Items[i].Evidence[j].Project == "" {
					batch.Items[i].Evidence[j].Project = *projectFlag
				}
			}
			for j := range batch.Items[i].Counterexamples {
				if batch.Items[i].Counterexamples[j].Project == "" {
					batch.Items[i].Counterexamples[j].Project = *projectFlag
				}
			}
		}
		resolver.canonicalizeEvidence(ctx, batch.Items[i].Evidence)
		resolver.canonicalizeEvidence(ctx, batch.Items[i].Counterexamples)
	}

	res, err := v.Upsert(user, batch.Items, insight.UpsertOptions{
		Stage:  *stage,
		DryRun: *dryRun,
	})
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(res)
}

func toStoreCitations(refs []insight.Evidence) []store.InsightEvidence {
	if len(refs) == 0 {
		return nil
	}
	out := make([]store.InsightEvidence, len(refs))
	for i, r := range refs {
		out[i] = store.InsightEvidence{
			Project: r.Project,
			Source:  r.Source,
			Session: r.Session,
			Turn:    r.Turn,
			ID:      r.ID,
			Proof:   r.Proof,
		}
	}
	return out
}

func fromStoreCitations(refs []store.InsightEvidence) []insight.Evidence {
	if len(refs) == 0 {
		return nil
	}
	out := make([]insight.Evidence, len(refs))
	for i, r := range refs {
		out[i] = insight.Evidence{
			Project: r.Project,
			Source:  r.Source,
			Session: r.Session,
			Turn:    r.Turn,
			ID:      r.ID,
			Proof:   r.Proof,
		}
	}
	return out
}

func verifyCardCitations(db store.Store, defaultProject string, policy store.CitationPolicy, evidence, counterexamples []insight.Evidence) ([]insight.Evidence, []insight.Evidence, error) {
	ev, ce, err := db.VerifyInsightCitations(defaultProject, policy, toStoreCitations(evidence), toStoreCitations(counterexamples))
	if err != nil {
		return nil, nil, err
	}
	return fromStoreCitations(ev), fromStoreCitations(ce), nil
}

func insightReviewCmd(db store.Store, args []string, out, diag io.Writer) error {
	f := newSubFlagSet("insight review", "list, accept, or drop staged candidate insights",
		"  retrospect insight review --user gosunuts\n  retrospect insight review --accept delete-passthrough-wrappers --dry-run\n  retrospect insight review --accept-all", diag)
	userFlag := f.String("user", "", "user handle")
	dirFlag := f.String("dir", "", "insights root directory")
	var accept, drop multiFlag
	f.Var(&accept, "accept", "card id or <scope>:<topic>#<id> to activate")
	acceptAll := f.Bool("accept-all", false, "activate all staged candidates")
	f.Var(&drop, "drop", "card id or <scope>:<topic>#<id> to discard")
	dryRun := f.Bool("dry-run", false, "preview review changes without mutating files")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return errors.New("unexpected positional arguments; run 'retrospect insight review --help'")
	}
	user, v, _, err := resolveInsightTarget(db, *userFlag, *dirFlag)
	if err != nil {
		return err
	}
	if err := requireUser(user, "retrospect insight review --user gosunuts"); err != nil {
		return err
	}
	res, err := v.Review(user, insight.ReviewOptions{
		Accept:    splitCSV(accept),
		AcceptAll: *acceptAll,
		Drop:      splitCSV(drop),
		DryRun:    *dryRun,
	})
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(res)
}

func insightSyncCmd(db store.Store, args []string, out, diag io.Writer) error {
	f := newSubFlagSet("insight sync", "compile active rules into host rule files (excluding mechanized rules)",
		"  retrospect insight sync --target ~/.gemini/config/rules/gosunuts-global.md\n  retrospect insight sync --dry-run", diag)
	var users, scopes, targets, traits multiFlag
	f.Var(&users, "user", "user handle(s)")
	dirFlag := f.String("dir", "", "insights root directory")
	f.Var(&scopes, "scope", "scopes to sync: global (default), trait, project")
	f.Var(&targets, "target", "destination Markdown rule file path(s)")
	f.Var(&traits, "trait", "optional trait slug(s)")
	project := f.String("project", "", "optional project slug")
	role := f.String("role", "", "target role: implementer (default) or verifier")
	source := f.String("source", "", "record successful delivery for this host (defaults to no attribution)")
	force := f.Bool("force", false, "overwrite unmanaged manual edits in target file")
	dryRun := f.Bool("dry-run", false, "preview sync changes without writing files")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return errors.New("unexpected positional arguments; run 'retrospect insight sync --help'")
	}
	defUser, v, defaults, err := resolveInsightTarget(db, "", *dirFlag)
	if err != nil {
		return err
	}
	uList := splitCSV(users)
	if len(uList) == 0 && defUser != "" {
		uList = []string{defUser}
	}
	if len(uList) == 0 {
		return requireUser("", "retrospect insight sync --user gosunuts --target ~/.gemini/config/rules/gosunuts-global.md")
	}
	tList := splitCSV(targets)
	if len(tList) == 0 {
		tList = defaults.SyncTargets
	}
	if len(tList) == 0 {
		return errors.New("no sync target specified; pass --target FILE:\n  retrospect insight sync --target ~/.gemini/config/rules/gosunuts-global.md")
	}
	scList := splitCSV(scopes)
	if len(scList) == 0 {
		scList = []string{insight.ScopeGlobal}
		if len(traits) > 0 {
			scList = append(scList, insight.ScopeTrait)
		}
		if strings.TrimSpace(*project) != "" {
			scList = append(scList, insight.ScopeProject)
		}
	}
	if *source != "" && !action.ValidSource(*source) {
		return errors.New("invalid host --source")
	}
	res, err := v.Sync(insight.SyncOptions{
		Users:   uList,
		Scopes:  scList,
		Targets: tList,
		Traits:  splitCSV(traits),
		Project: *project,
		Role:    *role,
		Force:   *force,
		DryRun:  *dryRun,
	})
	if err != nil {
		return err
	}
	if !*dryRun && *source != "" {
		for _, target := range res.Targets {
			if err := db.ReplaceDeliveries(target.Path, firstNonEmpty(*project, "*"), *source, res.Revisions, time.Now().UTC()); err != nil {
				return err
			}
		}
	}
	return json.NewEncoder(out).Encode(res)
}

func insightCheckCmd(ctx context.Context, db store.Store, args []string, out, diag io.Writer) error {
	f := newSubFlagSet("insight check", "measure pre- vs. post-rule recurrence rates across local Pebble history",
		"  retrospect insight check --project C:\\workspace\\portal-tunnel\n  retrospect insight check --user gosuda --user gosunuts", diag)
	var users, projects multiFlag
	f.Var(&users, "user", "user handle(s) to evaluate")
	dirFlag := f.String("dir", "", "insights root directory")
	f.Var(&projects, "project", "project ID(s) in Pebble to evaluate (repeatable)")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return errors.New("unexpected positional arguments; run 'retrospect insight check --help'")
	}
	defUser, v, _, err := resolveInsightTarget(db, "", *dirFlag)
	if err != nil {
		return err
	}
	uList := splitCSV(users)
	if len(uList) == 0 && defUser != "" {
		uList = []string{defUser}
	}
	if len(uList) == 0 {
		return requireUser("", "retrospect insight check --user gosunuts --project app")
	}
	canonical, err := buildStoreCanonicalMap(ctx, db)
	if err != nil {
		return err
	}
	items, err := v.CheckRecurrence(db, splitCSV(projects), uList, canonical)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(struct {
		Items []insight.RuleRecurrence `json:"items"`
	}{Items: items})
}

func insightCandidatesCmd(db store.Store, args []string, out, diag io.Writer) error {
	f := newSubFlagSet("insight candidates", "list active rules confirmed across projects, sessions, or members",
		"  retrospect insight candidates --user gosunuts\n  retrospect insight candidates --user * --org gosuda", diag)
	var users multiFlag
	f.Var(&users, "user", "user handle(s), '*' selects all users")
	orgFlag := f.String("org", "", "optional shared organization handle (for example: gosuda)")
	dirFlag := f.String("dir", "", "insights root directory")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return errors.New("unexpected positional arguments; run 'retrospect insight candidates --help'")
	}
	defUser, v, _, err := resolveInsightTarget(db, "", *dirFlag)
	if err != nil {
		return err
	}
	uList := splitCSV(users)
	if len(uList) == 1 && uList[0] == "*" {
		uList = nil
	} else if len(uList) == 0 {
		if *orgFlag != "" {
			uList = nil
		} else if defUser != "" {
			uList = []string{defUser}
		} else {
			return requireUser("", "retrospect insight candidates --user gosunuts")
		}
	}
	items, err := v.PromotionCandidates(insight.CandidateOptions{
		Users: uList,
		Org:   strings.TrimSpace(*orgFlag),
	})
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(struct {
		Items []insight.PromotionCandidate `json:"items"`
	}{Items: items})
}

func insightPromoteCmd(db store.Store, args []string, out, diag io.Writer) error {
	f := newSubFlagSet("insight promote", "promote an active rule across scopes (project -> trait -> global) or users (<member> -> gosuda)",
		"  retrospect insight promote --from project:portal-tunnel#no-wrappers --to trait:go-architecture\n  retrospect insight promote --from-user gosunuts --to-user gosuda --from global:architecture#delete-passthrough-wrappers", diag)
	userFlag := f.String("user", "", "source user handle (alias for --from-user)")
	fromUserFlag := f.String("from-user", "", "source user handle")
	toUserFlag := f.String("to-user", "", "destination user handle (for example: gosuda)")
	dirFlag := f.String("dir", "", "insights root directory")
	from := f.String("from", "", "source reference <scope>:<topic>#<id> (required)")
	to := f.String("to", "", "destination <scope>:<topic>[#<new-id>] (defaults to --from when --to-user differs)")
	dryRun := f.Bool("dry-run", false, "preview promotion without mutating files")
	if err := f.Parse(args); err != nil {
		return err
	}
	srcFlag := firstNonEmpty(*fromUserFlag, *userFlag)
	fromUser, v, _, err := resolveInsightTarget(db, srcFlag, *dirFlag)
	if err != nil {
		return err
	}
	if err := requireUser(fromUser, "retrospect insight promote --user gosunuts --from project:app#rule-1 --to trait:go-concurrency"); err != nil {
		return err
	}
	toUser := firstNonEmpty(*toUserFlag, fromUser)
	if f.NArg() != 0 || strings.TrimSpace(*from) == "" || (toUser == fromUser && strings.TrimSpace(*to) == "") {
		return errors.New("supply --from <scope>:<topic>#<id> and --to <scope>:<topic> (or --to-user <org>); example:\n  retrospect insight promote --from project:app#rule-1 --to trait:go-concurrency")
	}
	res, err := v.Promote(insight.PromoteOptions{
		FromUser: fromUser,
		ToUser:   toUser,
		FromRef:  *from,
		ToDest:   *to,
		DryRun:   *dryRun,
	})
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(res)
}

func insightTelemetryCmd(ctx context.Context, db store.Store, args []string, out, diag io.Writer) error {
	f := newSubFlagSet("insight telemetry", "export privacy-safe session steering & recurrence counts to <user>/telemetry/<snapshot>.json",
		"  retrospect insight telemetry --user gosunuts --project github.com/gosuda/portal-tunnel --snapshot latest\n  retrospect insight telemetry --user gosunuts --project github.com/gosuda/portal-tunnel --snapshot 2027-w01 --from 2027-01-01", diag)
	userFlag := f.String("user", "", "member user handle")
	dirFlag := f.String("dir", "", "insights root directory")
	snapshotFlag := f.String("snapshot", "latest", "snapshot file slug under <user>/telemetry/")
	var evalUsers, projects multiFlag
	f.Var(&evalUsers, "eval-user", "user handle(s) whose active rules are checked (defaults to gosuda + --user)")
	f.Var(&projects, "project", "exact local or canonical project ID (required, repeatable)")
	var fromTime, untilTime time.Time
	f.Func("from", "inclusive UTC date (YYYY-MM-DD) or RFC 3339 timestamp", func(s string) error {
		t, err := parseTimeBound(s)
		fromTime = t
		return err
	})
	f.Func("until", "exclusive UTC date (YYYY-MM-DD) or RFC 3339 timestamp", func(s string) error {
		t, err := parseTimeBound(s)
		untilTime = t
		return err
	})
	dryRun := f.Bool("dry-run", false, "compute telemetry without writing to the vault")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return errors.New("unexpected positional arguments; run 'retrospect insight telemetry --help'")
	}
	user, v, _, err := resolveInsightTarget(db, *userFlag, *dirFlag)
	if err != nil {
		return err
	}
	if err := requireUser(user, "retrospect insight telemetry --user gosunuts"); err != nil {
		return err
	}
	canonical, err := buildStoreCanonicalMap(ctx, db)
	if err != nil {
		return err
	}
	snap, err := insight.CollectTelemetry(db, v, insight.TelemetryOptions{
		User:         user,
		SnapshotID:   *snapshotFlag,
		EvalUsers:    splitCSV(evalUsers),
		Projects:     splitCSV(projects),
		From:         fromTime,
		Until:        untilTime,
		CanonicalMap: canonical,
	})
	if err != nil {
		return err
	}
	path, err := v.WriteTelemetry(snap, *dryRun)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(struct {
		DryRun   bool                      `json:"dry_run,omitempty"`
		Path     string                    `json:"path"`
		Snapshot insight.TelemetrySnapshot `json:"snapshot"`
	}{
		DryRun:   *dryRun,
		Path:     path,
		Snapshot: snap,
	})
}

func insightOrgReportCmd(db store.Store, args []string, out, diag io.Writer) error {
	f := newSubFlagSet("insight org-report", "aggregate member telemetry and vault cards into an organization improvement report",
		"  retrospect insight org-report --org gosuda --format markdown\n  retrospect insight org-report --org gosuda --snapshot 2027-w01 --format json", diag)
	orgFlag := f.String("org", "gosuda", "shared organization handle in the vault")
	dirFlag := f.String("dir", "", "insights root directory")
	var users multiFlag
	f.Var(&users, "user", "restrict aggregation to named user handle(s)")
	snapshotFlag := f.String("snapshot", "", "optional snapshot slug (defaults to each user's latest)")
	format := f.String("format", "markdown", "markdown or json")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || (*format != "markdown" && *format != "json") {
		return errors.New("invalid arguments; run 'retrospect insight org-report --help'")
	}
	_, v, _, err := resolveInsightTarget(db, "", *dirFlag)
	if err != nil {
		return err
	}
	uList := splitCSV(users)
	if len(uList) == 1 && uList[0] == "*" {
		uList = nil
	}
	rep, err := v.OrgReport(insight.OrgReportOptions{
		Org:        *orgFlag,
		Users:      uList,
		SnapshotID: strings.TrimSpace(*snapshotFlag),
	})
	if err != nil {
		return err
	}
	if *format == "json" {
		return json.NewEncoder(out).Encode(rep)
	}
	_, err = io.WriteString(out, rep.Markdown())
	return err
}

func insightMechanizeCmd(db store.Store, args []string, out, diag io.Writer) error {
	f := newSubFlagSet("insight mechanize", "graduate a rule to lint/test enforcement and retire it from prompt sync",
		"  retrospect insight mechanize --ref global:architecture#no-wrappers --by \"mpc-node/layer_dag_test.go\"\n  retrospect insight mechanize --ref trait:go-concurrency#epoch-cas --by \"ast-grep: rules/epoch.yml\" --dry-run", diag)
	userFlag := f.String("user", "", "user handle")
	dirFlag := f.String("dir", "", "insights root directory")
	ref := f.String("ref", "", "card reference <scope>:<topic>#<id> (required)")
	by := f.String("by", "", "enforcing test, linter, or check path (required)")
	dryRun := f.Bool("dry-run", false, "preview mechanization without mutating files")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || strings.TrimSpace(*ref) == "" || strings.TrimSpace(*by) == "" {
		return errors.New("supply --ref <scope>:<topic>#<id> and --by <enforcing-check>; example:\n  retrospect insight mechanize --ref global:architecture#no-wrappers --by \"layer_dag_test.go\"")
	}
	user, v, _, err := resolveInsightTarget(db, *userFlag, *dirFlag)
	if err != nil {
		return err
	}
	if err := requireUser(user, "retrospect insight mechanize --user gosunuts --ref global:architecture#no-wrappers --by \"layer_dag_test.go\""); err != nil {
		return err
	}
	res, err := v.Mechanize(user, *ref, *by, *dryRun)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(res)
}

type mcpMountQuery struct {
	Source         string   `json:"source,omitempty" jsonschema:"Record implementer delivery to this agent in the current project"`
	Users          []string `json:"users,omitempty" jsonschema:"User handles to mount (defaults to configured user)"`
	Traits         []string `json:"traits,omitempty" jsonschema:"Trait topic slugs to include (omit for all traits)"`
	IncludeProject *bool    `json:"include_project,omitempty" jsonschema:"Include insights for the current MCP project (default true)"`
	Role           string   `json:"role,omitempty" jsonschema:"implementer (default) or verifier (context-isolated falsification probes)"`
	MaxCards       int      `json:"max_cards,omitempty" jsonschema:"Optional card cap (1-200)"`
	Format         string   `json:"format,omitempty" jsonschema:"markdown (default) or json"`
}

type mcpSearchInsightsQuery struct {
	Users  []string `json:"users,omitempty" jsonschema:"User handles to search (defaults to configured user; '*' for all)"`
	Scopes []string `json:"scopes,omitempty" jsonschema:"Filter scopes: global, trait, project"`
	Topics []string `json:"topics,omitempty" jsonschema:"Filter topic slugs"`
	States []string `json:"states,omitempty" jsonschema:"Filter states: active, mechanized, candidate"`
	Query  string   `json:"query,omitempty" jsonschema:"Case-insensitive substring query"`
	Staged bool     `json:"staged,omitempty" jsonschema:"Read pending candidates in .staging/"`
}

type mcpProposeInsightInput struct {
	Scope           string             `json:"scope" jsonschema:"global, trait or project"`
	Topic           string             `json:"topic,omitempty" jsonschema:"Topic slug (for scope=project, defaults to current project slug)"`
	ID              string             `json:"id" jsonschema:"Kebab-case card slug identifier"`
	Title           string             `json:"title" jsonschema:"Concise imperative summary"`
	Impact          string             `json:"impact" jsonschema:"Engineering concern: correctness, reliability, security, performance, maintainability or verification"`
	Rule            string             `json:"rule" jsonschema:"Positive invariant or principle (1-2 sentences)"`
	Rejected        string             `json:"rejected" jsonschema:"Plausible anti-pattern rejected by the operator"`
	Trigger         string             `json:"trigger" jsonschema:"Condition when this rule applies"`
	Verify          string             `json:"verify" jsonschema:"Observable check of the engineering invariant against code, tests, or runtime behavior"`
	Watch           []string           `json:"watch,omitempty" jsonschema:"1-8 word-prefix probes for post-rule recurrence tracking"`
	Evidence        []insight.Evidence `json:"evidence" jsonschema:"1-50 message references in this project (>=1 human user request, or >=1 citation with concrete reproduction proof)"`
	Counterexamples []insight.Evidence `json:"counterexamples,omitempty" jsonschema:"Optional opposing or boundary message references in this project (total citations <= 50)"`
}

func insightTools(s *mcp.Server, db store.Store, project, defaultUser string, v insight.Vault) {
	resolveUsers := func(in []string) ([]string, error) {
		if len(in) == 1 && in[0] == "*" {
			return nil, nil
		}
		if len(in) > 0 {
			return in, nil
		}
		if defaultUser != "" {
			return []string{defaultUser}, nil
		}
		return nil, errors.New("supply users or configure a default user via 'retrospect insight init --user <handle>'")
	}

	register(s, "mount_insights", "Assemble active (non-mechanized) engineering judgments (global + traits + current project).", func(q mcpMountQuery) (any, error) {
		users, err := resolveUsers(q.Users)
		if err != nil {
			return nil, err
		}
		if len(users) == 0 {
			return nil, errors.New("mount_insights requires at least one explicit user handle")
		}
		proj := project
		if q.IncludeProject != nil && !*q.IncludeProject {
			proj = ""
		}
		bundle, err := v.Mount(insight.MountOptions{
			Users:    users,
			Traits:   q.Traits,
			Project:  proj,
			Role:     q.Role,
			MaxCards: q.MaxCards,
		})
		if err != nil {
			return nil, err
		}
		if q.Source != "" {
			if !action.ValidSource(q.Source) || proj == "" || q.Role == insight.RoleVerifier {
				return nil, errors.New("source requires an implementer project mount")
			}
			if err := db.ReplaceDeliveries("mcp-mount", proj, q.Source, bundle.Revisions(), time.Now().UTC()); err != nil {
				return nil, err
			}
		}
		if q.Format == "json" {
			return bundle, nil
		}
		return map[string]any{
			"users":               bundle.Users,
			"project_topic":       bundle.ProjectTopic,
			"active_matched":      bundle.ActiveMatched,
			"mechanized_excluded": bundle.MechanizedCount,
			"truncated":           bundle.Truncated,
			"markdown":            bundle.Markdown(),
		}, nil
	})

	register(s, "search_insights", "Search distilled engineering judgments by user, scope, topic, state, or text.", func(q mcpSearchInsightsQuery) (any, error) {
		users, err := resolveUsers(q.Users)
		if err != nil {
			return nil, err
		}
		cards, err := v.List(insight.ListFilter{
			Users:  users,
			Scopes: q.Scopes,
			Topics: q.Topics,
			States: q.States,
			Text:   q.Query,
			Staged: q.Staged,
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"items": cards}, nil
	})

	register(s, "propose_insight", "With consent, stage an evidence-backed engineering invariant. Exclude chat preferences, agent settings and one-off instructions.", func(in mcpProposeInsightInput) (any, error) {
		if defaultUser == "" {
			return nil, errors.New("configure --user on 'retrospect mcp' or run 'retrospect insight init --user <handle>' first")
		}
		topic := strings.TrimSpace(in.Topic)
		if in.Scope == insight.ScopeProject && topic == "" {
			topic = insight.ProjectSlug(project)
		}
		verifiedEv, verifiedCounter, err := verifyCardCitations(db, project, store.ProjectProposal, in.Evidence, in.Counterexamples)
		if err != nil {
			return nil, err
		}
		resolver, err := newProjectResolver(db)
		if err != nil {
			return nil, err
		}
		resolver.canonicalizeEvidence(context.Background(), verifiedEv)
		resolver.canonicalizeEvidence(context.Background(), verifiedCounter)
		card := insight.Card{
			User:            defaultUser,
			Scope:           in.Scope,
			Topic:           topic,
			ID:              in.ID,
			Title:           in.Title,
			Impact:          in.Impact,
			Rule:            in.Rule,
			Rejected:        in.Rejected,
			Trigger:         in.Trigger,
			Verify:          in.Verify,
			Watch:           in.Watch,
			Evidence:        verifiedEv,
			Counterexamples: verifiedCounter,
		}
		return v.Upsert(defaultUser, []insight.Card{card}, insight.UpsertOptions{Stage: true})
	})

	register(s, "observe_insight", "Record an explicitly reviewed human feedback event for this project. Confirm applicability and use of the rule; do not submit inferred guesses.", func(q observationInput) (any, error) {
		return observeFeedback(db, v, defaultUser, project, q)
	})

	register(s, "check_insights", "Report confirmed and estimated feedback separately for active rules in this project.", func(struct{}) (any, error) {
		if defaultUser == "" {
			return nil, errors.New("configure --user on 'retrospect mcp' or run 'retrospect insight init --user <handle>' first")
		}
		items, err := v.CheckRecurrence(db, []string{project}, []string{defaultUser}, nil)
		if err != nil {
			return nil, err
		}
		return map[string]any{"items": items}, nil
	})

	type mcpCandidatesQuery struct {
		Users []string `json:"users,omitempty" jsonschema:"Optional user handles ('*' for all users; defaults to configured user)"`
		Org   string   `json:"org,omitempty" jsonschema:"Optional shared organization handle (for example: gosuda) for cross-member candidates"`
	}

	register(s, "list_promotion_candidates", "List active rules confirmed across projects, sessions, or members.", func(q mcpCandidatesQuery) (any, error) {
		users, err := resolveUsers(q.Users)
		if err != nil {
			return nil, err
		}
		items, err := v.PromotionCandidates(insight.CandidateOptions{
			Users: users,
			Org:   strings.TrimSpace(q.Org),
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"items": items}, nil
	})
}
