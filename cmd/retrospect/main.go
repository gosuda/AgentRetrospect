// Command retrospect collects and searches local conversation evidence.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"time"

	"github.com/gosuda/AgentRetrospect/action"
	"github.com/gosuda/AgentRetrospect/adapter"
	"github.com/gosuda/AgentRetrospect/skill"
	"github.com/gosuda/AgentRetrospect/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const help = `retrospect: explore local conversation history with your agent

  enable SOURCE | disable SOURCE      opt in or stop collection
  exclude PROJECT | include PROJECT   block or unblock future imports
  capabilities                        show native readers and v1 JSONL capabilities
  skill install --dir DIR [--skill agent-retrospect|agent-retrospect-career|agent-retrospect-distill|agent-retrospect-pr|all]
  project register|alias ID PATH      confirm a workspace mapping
  project list                         list workspace mappings
  status                              show settings and session IDs as JSON
  explore --project ID [--text TEXT ...] [--words] [--role user|assistant] [--model ID] [--source NAME]
          [--session ID] [--from DATE --until DATE] [--offset N --limit N]
  mcp --project ID [--annotations] [--insights] [--user HANDLE] [--insights-dir PATH]
                                      serve project tools on stdio
  insight init|list|mount|upsert|review|sync|check|candidates|promote|mechanize ...
                                      manage user-scoped distilled insights and recurrence checks
  save-note --project ID < note.json    append an observation or decision
  notes --project ID [--topic TOPIC] [--text TEXT ...] [--from DATE --until DATE] [--limit N]
  delete-note --project ID --id ID    erase one saved note by ID
  annotate --project ID               replace request labels from a JSON batch on stdin
  annotations --project ID [--unclassified] [--offset N --limit N]
  trends --project ID [--interval day|week|month|quarter|year|all]
      annotations and trends: [--source NAME --from DATE --until DATE]
      [--label DIMENSION=VALUE ...]
  import --source NAME [--project ID] [--format jsonl] [--diagnostics json] [FILE ...]
  watch  --source NAME [--project ID] [--interval 5s] FILE_OR_GLOB ...
  collect                             same flags as import; quiet, fail-open
  report --project ID [--source NAME] [--from DATE --until DATE] [--format markdown|json]
                      [--compare-from DATE --compare-until DATE]
  context --project ID --text TEXT [--text TEXT ...] [--words] [--source NAME] [--session ID]
          [--role user|assistant] [--model ID] [--limit 6] [--from DATE --until DATE]
  show --project ID --source NAME --session ID [--turn ID]
  clear-notes --project ID            erase notes, prior findings and legacy decisions, not labels
  clear-annotations --project ID      erase only this project's request labels
  delete --project ID --source NAME --session ID

Native files: %s. Other sources use v1 JSONL.
Dates: YYYY-MM-DD UTC or RFC 3339 (normalized to UTC); until is exclusive. Data: RETROSPECT_HOME or user config/AgentRetrospect.
`

func main() {
	args := os.Args[1:]
	if len(args) > 0 && args[0] == "collect" {
		// Never send errors, output or instructions back into a calling agent.
		log.SetOutput(io.Discard)
		deadline := time.AfterFunc(2*time.Second, func() { os.Exit(0) })
		defer deadline.Stop()
		_ = run(context.Background(), args, os.Stdin, io.Discard, io.Discard)
		return
	}
	ctx := context.Background()
	if len(args) > 0 && args[0] == "watch" {
		var stop context.CancelFunc
		ctx, stop = signal.NotifyContext(ctx, os.Interrupt)
		defer stop()
	}
	if err := run(ctx, args, os.Stdin, os.Stdout, os.Stderr); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "retrospect:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, in io.Reader, out, diagnostics io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		_, err := fmt.Fprintf(out, help, strings.Join(adapter.Names(), ", "))
		return err
	}
	if args[0] == "capabilities" {
		if len(args) != 1 {
			return errors.New("capabilities takes no arguments")
		}
		readers := map[string]adapter.Adapter{}
		for _, name := range adapter.Names() {
			readers[name], _ = adapter.Resolve(name, "auto")
		}
		readers["jsonl"], _ = adapter.Resolve("", "jsonl")
		return json.NewEncoder(out).Encode(readers)
	}
	if args[0] == "skill" {
		return skillCommand(args[1:], in, out, diagnostics)
	}
	db, err := store.Open(os.Getenv("RETROSPECT_HOME"))
	if err != nil {
		return err
	}
	command, args := args[0], args[1:]
	switch command {
	case "enable", "disable", "exclude", "include":
		if len(args) != 1 {
			return fmt.Errorf("%s expects one name", command)
		}
		return db.Configure(command, args[0])
	case "project":
		return projectIdentity(ctx, db, args, in, out)
	case "insight":
		return insightCommand(db, args, in, out, diagnostics)
	case "explore":
		return exploreCommand(db, args, out, diagnostics)
	case "annotate", "annotations", "trends":
		return classificationCommand(db, command, args, in, out, diagnostics)
	case "status":
		if len(args) != 0 {
			return errors.New("status takes no arguments")
		}
		status, err := db.Status()
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(status)
	case "import", "watch", "collect":
		return collect(ctx, db, command, args, in, out, diagnostics)
	case "mcp", "save-note", "notes", "delete-note", "report", "context", "show", "clear-notes", "clear-annotations", "delete":
		return projectCommand(ctx, db, command, args, in, out, diagnostics)
	default:
		return errors.New("unknown command; see retrospect help")
	}
}

func projectCommand(ctx context.Context, db store.Store, command string, args []string, in io.Reader, out, diagnostics io.Writer) error {
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	var opts action.ReportOptions
	var source, session, turn, noteID string
	var noteLimit int
	var topic string
	flags.StringVar(&opts.Project, "project", "", "project ID (required)")
	date := func(name string, dst *time.Time) {
		flags.Func(name, "UTC date (YYYY-MM-DD) or RFC 3339 timestamp", func(s string) error {
			t, err := parseTimeBound(s)
			*dst = t
			return err
		})
	}
	if command == "delete" || command == "show" {
		if command == "show" {
			flags.StringVar(&turn, "turn", "", "restrict to one turn")
		}
		flags.StringVar(&source, "source", "", "source name")
		flags.StringVar(&session, "session", "", "session ID")
	}
	var query searchQuery
	var annotations, insights bool
	var mcpUser, mcpInsightsDir string
	switch command {
	case "context":
		query.scope.flags(flags)
		flags.StringVar(&query.Session, "session", "", "session ID")
		flags.StringVar(&query.Role, "role", "", "match user or assistant messages (default both)")
		flags.StringVar(&query.Model, "model", "", "exact model identifier")
		addTextFlag(flags, &query, "literal text or --words terms in a request or reply (repeatable)")
		flags.BoolVar(&query.Words, "words", false, "require all Unicode words in --text in any order (append * for prefix)")
		flags.IntVar(&query.Limit, "limit", 6, "maximum contextual examples (1-50)")
	case "notes":
		flags.StringVar(&topic, "topic", "", "exact decision topic")
		addTextFlag(flags, &query, "literal text in a note or decision (repeatable)")
		date("from", &opts.From)
		date("until", &opts.Until)
		flags.Func("limit", "latest 1-500 notes (default all)", func(s string) error {
			n, err := strconv.Atoi(s)
			if err != nil || n < 1 || n > 500 {
				return errors.New("use note limit 1-500")
			}
			noteLimit = n
			return nil
		})
	case "delete-note":
		flags.StringVar(&noteID, "id", "", "note ID (required)")
	case "mcp":
		flags.BoolVar(&annotations, "annotations", false, "enable label and trend tools")
		flags.BoolVar(&insights, "insights", false, "enable 2nd-stage distilled insight tools")
		flags.StringVar(&mcpUser, "user", "", "default user handle for insight tools")
		flags.StringVar(&mcpInsightsDir, "insights-dir", "", "insights root directory")
	case "report":
		flags.StringVar(&opts.Source, "source", "", "restrict to one source")
		date("from", &opts.From)
		date("until", &opts.Until)
		date("compare-from", &opts.CompareFrom)
		date("compare-until", &opts.CompareUntil)
		flags.StringVar(&opts.Format, "format", "markdown", "markdown or json")
	}
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || !action.ValidID(opts.Project) {
		return errors.New("supply --project ID and flags only")
	}
	switch command {
	case "mcp":
		mcpOpts := mcpOptions{Annotations: annotations}
		if insights {
			u, v, _, err := resolveInsightTarget(db, mcpUser, mcpInsightsDir)
			if err != nil {
				return err
			}
			mcpOpts.Insights = true
			mcpOpts.User = u
			mcpOpts.Vault = v
		}
		return server(db, opts.Project, mcpOpts).Run(ctx, &mcp.StdioTransport{})
	case "context":
		packet, err := query.exchanges(db, opts.Project)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(packet)
	case "save-note":
		var input store.NoteInput
		decoder := json.NewDecoder(in)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&input); err != nil || decoder.Decode(new(json.RawMessage)) != io.EOF {
			return errors.New("expected one note JSON object on stdin")
		}
		item, err := db.SaveNote(opts.Project, input)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(item)
	case "notes":
		items, err := db.NotesFiltered(opts.Project, topic, opts.From, opts.Until, noteLimit, query.normalizedTerms()...)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(items)
	case "delete-note":
		return db.DeleteNote(opts.Project, noteID)
	case "delete":
		if !action.ValidSource(source) || !action.ValidID(session) {
			return errors.New("supply --source and --session")
		}
		return db.Delete(opts.Project, source, session)
	case "clear-annotations":
		return db.ClearAnnotations(opts.Project)
	case "clear-notes":
		return db.ClearNotes(opts.Project)
	case "show":
		if !action.ValidSource(source) || !action.ValidID(session) {
			return errors.New("supply --source and --session")
		}
		rows, err := db.SessionEvents(opts.Project, source, session, turn)
		if err != nil {
			return err
		}
		encoder := json.NewEncoder(out)
		for _, row := range rows {
			if err := encoder.Encode(row); err != nil {
				return err
			}
		}
		return nil
	}
	if opts.CompareFrom.IsZero() != opts.CompareUntil.IsZero() {
		return errors.New("supply both comparison dates")
	}
	report, err := action.AnalyzeStream(func(visit func(action.Event) error) error {
		return db.ScanEvents(opts.Project, time.Time{}, time.Time{}, visit)
	}, opts)
	if err != nil {
		return err
	}
	return report.Write(out, opts.Format)
}

func skillCommand(args []string, in io.Reader, out, diagnostics io.Writer) error {
	if len(args) == 0 || args[0] != "install" {
		return errors.New("use retrospect skill install --dir DIR [--skill agent-retrospect|agent-retrospect-career|agent-retrospect-distill|agent-retrospect-pr|all]")
	}
	flags := flag.NewFlagSet("skill install", flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	var dir, selection string
	flags.StringVar(&dir, "dir", "", "destination skills directory (required)")
	flags.StringVar(&selection, "skill", "all", "agent-retrospect, agent-retrospect-career, agent-retrospect-distill, agent-retrospect-pr or all")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("supply --dir DIR and optional --skill NAME only")
	}
	return skill.Install(dir, selection, in, out)
}
