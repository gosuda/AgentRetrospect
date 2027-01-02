package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"time"

	"github.com/gosuda/AgentRetrospect/core"
	"github.com/gosuda/AgentRetrospect/ingest"
	"github.com/gosuda/AgentRetrospect/local"
	"github.com/gosuda/AgentRetrospect/vault"
)

func (env Env) cmdRule(ctx context.Context, args []string, in io.Reader, out, diag io.Writer) error {
	if len(args) == 0 {
		return errors.New("expected rule subcommand: list, stage, accept, drop, promote, candidates, mechanize, or personal")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "personal":
		f := newFlagSet("rule personal", diag)
		source := f.String("source", "", "agent source receiving private mount")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		md, err := env.PersonalMount(ctx, *source, cwd)
		if err != nil {
			return err
		}
		_, err = io.WriteString(out, md)
		return err

	case "list":
		f := newFlagSet("rule list", diag)
		var owners, scopes, topics, states multiFlag
		f.Var(&owners, "user", "owner handle(s), '*' for all")
		vaultDir := f.String("vault", "", "vault root directory")
		f.Var(&scopes, "scope", "global, trait, project")
		f.Var(&topics, "topic", "topic or trait slug")
		f.Var(&states, "state", "active, mechanized")
		project := f.String("project", "", "project ID")
		role := f.String("role", "", "mount role when --format markdown: implementer or verifier")
		source := f.String("source", "", "record implementer delivery for --project")
		query := f.String("query", "", "substring filter")
		staged := f.Bool("staged", false, "list locally staged candidates")
		format := f.String("format", "json", "json or markdown")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		user, v, st, err := env.OpenVault("", *vaultDir)
		if err != nil {
			return err
		}
		ownerList := splitCSV(owners)
		if len(ownerList) == 0 && user != "" {
			ownerList = []string{user}
		}
		if *staged {
			var items []core.Rule
			for _, c := range st.Candidates {
				if len(ownerList) > 0 && !(len(ownerList) == 1 && ownerList[0] == "*") && !slices.Contains(ownerList, c.Owner) {
					continue
				}
				items = append(items, c)
			}
			if *format == "markdown" {
				_, err := io.WriteString(out, vault.FormatRulesMarkdown(items))
				return err
			}
			return json.NewEncoder(out).Encode(map[string]any{"items": items})
		}
		if *role != "" || *source != "" {
			if len(ownerList) == 0 {
				return errors.New("supply --user HANDLE")
			}
			bundle, err := v.Mount(vault.MountOptions{
				Owners: ownerList, Scopes: splitCSV(scopes), Traits: splitCSV(topics),
				Project: *project, Role: *role,
			})
			if err != nil {
				return err
			}
			if *source != "" {
				if !core.ValidID(*project) || *role == core.RoleVerifier {
					return errors.New("--source requires implementer role and --project ID")
				}
				if err := env.Store.ReplaceDeliveries("cli_mount", "cli", core.CanonicalProjectID(*project), *source, bundle.Revisions(), time.Now().UTC()); err != nil {
					return err
				}
			}
			if *format == "markdown" {
				_, err := io.WriteString(out, bundle.Markdown())
				return err
			}
			return json.NewEncoder(out).Encode(bundle)
		}
		items, err := v.List(vault.ListFilter{
			Owners: ownerList, Scopes: splitCSV(scopes), Topics: splitCSV(topics),
			States: splitCSV(states), ProjectID: *project, Query: *query,
		})
		if err != nil {
			return err
		}
		if *format == "markdown" {
			_, err := io.WriteString(out, vault.FormatRulesMarkdown(items))
			return err
		}
		return json.NewEncoder(out).Encode(map[string]any{"items": items})

	case "stage":
		f := newFlagSet("rule stage", diag)
		userFlag := f.String("user", "", "owner handle")
		projectFlag := f.String("project", "", "default project ID for citations")
		fileFlag := f.String("file", "", "read JSON {\"items\":[...]} from file instead of stdin")
		allowExternal := f.Bool("allow-external-citations", false, "skip local event verification for foreign citations")
		activateNow := f.Bool("activate", false, "write directly to Git vault as active instead of local staging (human citations required)")
		vaultDir := f.String("vault", "", "vault root directory (when --activate is set)")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		user, v, st, err := env.OpenVault(*userFlag, *vaultDir)
		if err != nil {
			return err
		}
		if !core.ValidSlug(user) {
			return errors.New("supply --user <handle>")
		}
		if *activateNow && *allowExternal {
			return errors.New("--allow-external-citations cannot be combined with --activate")
		}
		reader := in
		if *fileFlag != "" {
			raw, err := os.ReadFile(*fileFlag)
			if err != nil {
				return err
			}
			reader = bytes.NewReader(raw)
		}
		var batch struct {
			Items []core.Rule `json:"items"`
		}
		dec := json.NewDecoder(reader)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&batch); err != nil || len(batch.Items) == 0 || dec.Decode(new(any)) != io.EOF {
			return errors.New("expected single JSON object {\"items\":[...]} with >=1 rule")
		}
		for i := range batch.Items {
			r := &batch.Items[i]
			if !*allowExternal {
				cit, counter, err := env.Store.VerifyCitations(*projectFlag, !*activateNow, r.Citations, r.Counterexamples)
				if err != nil {
					return fmt.Errorf("rule %d (%s): %w", i+1, r.ID, err)
				}
				r.Citations, r.Counterexamples = cit, counter
			}
			for j := range r.Citations {
				pid, _ := ingest.DetectProject(ctx, firstNonEmpty(r.Citations[j].Project, *projectFlag), st.Bindings)
				r.Citations[j].Project = pid
			}
			for j := range r.Counterexamples {
				pid, _ := ingest.DetectProject(ctx, firstNonEmpty(r.Counterexamples[j].Project, *projectFlag), st.Bindings)
				r.Counterexamples[j].Project = pid
			}
			r.Owner = firstNonEmpty(r.Owner, user)
		}
		if *activateNow {
			changes, err := v.Upsert(user, batch.Items, vault.UpsertOptions{})
			if err != nil {
				return err
			}
			return json.NewEncoder(out).Encode(map[string]any{"changes": changes})
		}
		stagedRefs, err := env.StageCandidatesWithVaultCheck(v, user, batch.Items)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(map[string]any{"staged": stagedRefs})

	case "accept", "drop":
		f := newFlagSet("rule "+sub, diag)
		userFlag := f.String("user", "", "owner handle")
		vaultDir := f.String("vault", "", "vault root directory")
		all := f.Bool("all", false, "accept or drop all staged candidates for --user")
		dryRun := f.Bool("dry-run", false, "preview without modifying state or vault")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		user, v, _, err := env.OpenVault(*userFlag, *vaultDir)
		if err != nil || !core.ValidSlug(user) {
			return errors.New("supply --user <handle>")
		}
		selectors := f.Args()
		if !*all && len(selectors) == 0 {
			return fmt.Errorf("supply rule IDs/refs or --all for 'rule %s'", sub)
		}
		var acceptList, dropList []string
		if sub == "accept" {
			acceptList = selectors
		} else {
			dropList = selectors
			if *all {
				st, err := env.Store.ReadState()
				if err != nil {
					return err
				}
				for _, c := range st.Candidates {
					if c.Owner == user {
						dropList = append(dropList, c.Ref())
					}
				}
				*all = false
			}
		}
		accepted, dropped, remaining, err := env.Store.TakeCandidates(user, *all, acceptList, dropList, *dryRun)
		if err != nil {
			return err
		}
		var changes []vault.RuleChange
		if len(accepted) > 0 {
			for i := range accepted {
				accepted[i].State = core.StateActive
				accepted[i].AppliedAt = time.Now().UTC().Format(time.RFC3339)
			}
			changes, err = v.Upsert(user, accepted, vault.UpsertOptions{DryRun: *dryRun})
			if err != nil {
				if !*dryRun {
					for _, c := range accepted {
						_ = env.Store.StageCandidate(c)
					}
				}
				return err
			}
		}
		return json.NewEncoder(out).Encode(map[string]any{
			"dry_run":   *dryRun,
			"accepted":  changes,
			"dropped":   dropped,
			"remaining": len(remaining),
		})

	case "candidates":
		f := newFlagSet("rule candidates", diag)
		var owners multiFlag
		f.Var(&owners, "user", "owner handle(s), '*' for all")
		org := f.String("org", "", "organization handle")
		vaultDir := f.String("vault", "", "vault root directory")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		user, v, _, err := env.OpenVault("", *vaultDir)
		if err != nil {
			return err
		}
		uList := splitCSV(owners)
		if len(uList) == 0 && *org == "" && user != "" {
			uList = []string{user}
		}
		items, err := v.PromotionCandidates(uList, *org)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(map[string]any{"items": items})

	case "promote":
		f := newFlagSet("rule promote", diag)
		fromUser := f.String("from-user", "", "source owner handle")
		toUser := f.String("to-user", "", "destination owner handle")
		vaultDir := f.String("vault", "", "vault root directory")
		fromRef := f.String("from", "", "source <scope>:<topic>#<id>")
		toDest := f.String("to", "", "destination <scope>:<topic>[#<id>]")
		dryRun := f.Bool("dry-run", false, "preview promotion")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		user, v, _, err := env.OpenVault(*fromUser, *vaultDir)
		if err != nil || !core.ValidSlug(user) {
			return errors.New("supply --from-user <handle>")
		}
		res, err := v.Promote(vault.PromoteOptions{
			FromOwner: user,
			ToOwner:   firstNonEmpty(*toUser, user),
			FromRef:   *fromRef,
			ToDest:    *toDest,
			DryRun:    *dryRun,
		})
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(res)

	case "mechanize":
		f := newFlagSet("rule mechanize", diag)
		userFlag := f.String("user", "", "owner handle")
		vaultDir := f.String("vault", "", "vault root directory")
		ref := f.String("ref", "", "rule <scope>:<topic>#<id>")
		by := f.String("by", "", "enforcing test, check, or linter path")
		dryRun := f.Bool("dry-run", false, "preview mechanization")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		user, v, _, err := env.OpenVault(*userFlag, *vaultDir)
		if err != nil || !core.ValidSlug(user) {
			return errors.New("supply --user <handle>")
		}
		rule, path, err := v.Mechanize(user, *ref, *by, *dryRun)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(map[string]any{
			"dry_run":     *dryRun,
			"ref":         rule.Ref(),
			"state":       rule.State,
			"enforced_by": rule.EnforcedBy,
			"path":        path,
		})

	default:
		return fmt.Errorf("unknown rule subcommand %q", sub)
	}
}

func (env Env) cmdObserve(ctx context.Context, args []string, out, diag io.Writer) error {
	if len(args) == 0 {
		return errors.New("expected observe subcommand: candidates, record, health, reflect, benchmark, telemetry, or org-report")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "reflect":
		f := newFlagSet("observe reflect", diag)
		project := f.String("project", "", "project ID (required)")
		source := f.String("source", "", "optional agent source filter")
		fromStr := f.String("from", "", "inclusive UTC start")
		untilStr := f.String("until", "", "exclusive UTC end")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 0 || !core.ValidID(*project) {
			return errors.New("supply --project ID and flags only")
		}
		if *source != "" && !core.ValidSource(*source) {
			return errors.New("invalid --source")
		}
		from, err := parseOptionalTime(*fromStr)
		if err != nil {
			return err
		}
		until, err := parseOptionalTime(*untilStr)
		if err != nil {
			return err
		}
		events, err := env.Store.Events(*project)
		if err != nil {
			return err
		}
		rep, err := local.ReflectProject(*project, events, *source, from, until)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(rep)

	case "benchmark":
		f := newFlagSet("observe benchmark", diag)
		file := f.String("file", "", "local consented labeled JSONL (id, previous_reply, request, outcome/label); defaults to synthetic Korean & English suite")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 0 {
			return errors.New("use observe benchmark [--file PATH]")
		}
		var reader io.Reader
		if *file != "" {
			fh, err := os.Open(*file)
			if err != nil {
				return err
			}
			defer fh.Close()
			reader = fh
		}
		rep, err := local.BenchmarkFeedback(reader)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(rep)

	case "candidates":
		f := newFlagSet("observe candidates", diag)
		userFlag := f.String("user", "", "rule owner")
		vaultDir := f.String("vault", "", "vault root directory")
		project := f.String("project", "", "local project ID")
		ref := f.String("ref", "", "active rule <scope>:<topic>#<id>")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		user, v, _, err := env.OpenVault(*userFlag, *vaultDir)
		if err != nil {
			return err
		}
		res, err := env.listRuleObservationCandidates(v, user, *project, *ref)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(res)

	case "record":
		f := newFlagSet("observe record", diag)
		userFlag := f.String("user", "", "rule owner")
		vaultDir := f.String("vault", "", "vault root directory")
		project := f.String("project", "", "local project ID")
		ref := f.String("ref", "", "active rule <scope>:<topic>#<id>")
		source := f.String("source", "", "event source")
		session := f.String("session", "", "session ID")
		turn := f.String("turn", "", "turn ID")
		eventID := f.String("event", "", "human request event ID")
		outcome := f.String("outcome", "", "violation, ok, exception, unrelated, or uncertain")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		user, v, _, err := env.OpenVault(*userFlag, *vaultDir)
		if err != nil {
			return err
		}
		obs, err := env.recordExplicitObservation(v, user, *project, *ref, *source, *session, *turn, *eventID, *outcome)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(obs)

	case "health":
		f := newFlagSet("observe health", diag)
		var owners, projects multiFlag
		f.Var(&owners, "user", "owner handle(s)")
		f.Var(&projects, "project", "project ID(s)")
		vaultDir := f.String("vault", "", "vault root directory")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		user, v, _, err := env.OpenVault("", *vaultDir)
		if err != nil {
			return err
		}
		uList := splitCSV(owners)
		if len(uList) == 0 && user != "" {
			uList = []string{user}
		}
		items, err := env.ComputeRecurrence(ctx, v, uList, splitCSV(projects), time.Time{}, time.Time{})
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(map[string]any{"items": items})

	case "telemetry":
		f := newFlagSet("observe telemetry", diag)
		userFlag := f.String("user", "", "member handle")
		vaultDir := f.String("vault", "", "vault root directory")
		snapshot := f.String("snapshot", "latest", "snapshot ID slug")
		var projects, evalUsers multiFlag
		f.Var(&projects, "project", "project ID(s) (required)")
		f.Var(&evalUsers, "eval-user", "evaluated rule owner(s)")
		fromStr := f.String("from", "", "inclusive UTC start")
		untilStr := f.String("until", "", "exclusive UTC end")
		dryRun := f.Bool("dry-run", false, "compute without writing file")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		from, err := parseOptionalTime(*fromStr)
		if err != nil {
			return err
		}
		until, err := parseOptionalTime(*untilStr)
		if err != nil {
			return err
		}
		user, v, _, err := env.OpenVault(*userFlag, *vaultDir)
		if err != nil {
			return err
		}
		snap, err := env.CollectTelemetry(ctx, v, user, *snapshot, splitCSV(projects), splitCSV(evalUsers), from, until, time.Now().UTC())
		if err != nil {
			return err
		}
		path, err := v.WriteTelemetry(snap, *dryRun)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(map[string]any{"dry_run": *dryRun, "path": path, "snapshot": snap})

	case "org-report":
		f := newFlagSet("observe org-report", diag)
		org := f.String("org", "gosuda", "organization handle")
		vaultDir := f.String("vault", "", "vault root directory")
		var owners multiFlag
		f.Var(&owners, "user", "filter member handle(s)")
		snapshot := f.String("snapshot", "", "optional snapshot slug")
		format := f.String("format", "markdown", "markdown or json")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		_, v, _, err := env.OpenVault("", *vaultDir)
		if err != nil {
			return err
		}
		rep, err := v.OrgReport(*org, splitCSV(owners), *snapshot)
		if err != nil {
			return err
		}
		if *format == "json" {
			return json.NewEncoder(out).Encode(rep)
		}
		_, err = io.WriteString(out, rep.Markdown())
		return err

	default:
		return fmt.Errorf("unknown observe subcommand %q", sub)
	}
}
