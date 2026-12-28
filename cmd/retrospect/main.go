// Command retrospect collects local conversation evidence and guides workflow reviews.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/gosuda/AgentRetrospect/adapter"
	"io"
	"log"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/gosuda/AgentRetrospect/action"
	"github.com/gosuda/AgentRetrospect/skill"
	"github.com/gosuda/AgentRetrospect/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const help = `retrospect: explore local conversation history with your agent

  enable SOURCE | disable SOURCE      opt in or stop collection
  exclude PROJECT | include PROJECT   block or unblock future imports
  capabilities                        show native readers and v1 JSONL capabilities
  project register|alias ID PATH      confirm a workspace mapping
  project list                         list workspace mappings
  status                              show settings and session IDs as JSON
  explore --project ID [--text TEXT] [--role user|assistant] [--source NAME]
          [--session ID] [--from DATE --until DATE] [--offset N --limit N]
  mcp --project ID                    serve project tools on stdio
  findings --project ID               read unapproved agent observations
  annotate --project ID               replace request labels from a JSON batch on stdin
  annotations --project ID [--unclassified] [--offset N --limit N]
  trends --project ID [--interval day|week|month|quarter|year|all]
      annotations and trends: [--source NAME --from DATE --until DATE]
      [--label DIMENSION=VALUE ...]
  skill [--install DIR]               print or install the portable agent skill
  skill career [--install DIR]        print or install the optional career and resume skill
  import --source NAME [--project ID] [--format jsonl] [--diagnostics json] [FILE ...]
  watch  --source NAME [--project ID] [--interval 5s] FILE_OR_GLOB ...
  collect                             same flags as import; quiet, fail-open
  report --project ID [--from DATE --until DATE] [--min 2] [--format markdown|json]
                      [--compare-from DATE --compare-until DATE]
  review --project ID [--from DATE --until DATE] [--min 2] [--pattern ID | --finding ID] [--coach PROGRAM]
  context --project ID (--text TEXT | --pattern ID) [--limit 6] [--from DATE --until DATE]
  brief --project ID                  active plans to share with another agent
  show --project ID --source NAME --session ID [--turn ID]
  history --project ID                list saved review decisions as JSON
  clear-reviews --project ID          erase decisions and findings, not labels
  clear-annotations --project ID      erase only this project's request labels
  delete --project ID --source NAME --session ID

Native files: %s. Other sources use v1 JSONL.
Dates: YYYY-MM-DD UTC; until is exclusive. Data: RETROSPECT_HOME or user config/AgentRetrospect.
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
	if args[0] == "skill" {
		instructions, install := skill.Instructions, skill.Install
		args = args[1:]
		if len(args) > 0 && args[0] == "career" {
			instructions, install = skill.CareerInstructions, skill.InstallCareer
			args = args[1:]
		}
		if len(args) == 0 {
			_, err := io.WriteString(out, instructions)
			return err
		}
		if len(args) == 2 && args[0] == "--install" {
			return install(args[1])
		}
		return errors.New("usage: retrospect skill [career] [--install DIR]")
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
	case "mcp", "findings", "report", "review", "context", "history", "brief", "show", "clear-reviews", "clear-annotations", "delete":
		return projectCommand(ctx, db, command, args, in, out, diagnostics)
	default:
		return errors.New("unknown command; see retrospect help")
	}
}

func projectCommand(ctx context.Context, db store.Store, command string, args []string, in io.Reader, out, diagnostics io.Writer) error {
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	var opts action.ReportOptions
	var source, session, turn, coach, pattern string
	flags.StringVar(&opts.Project, "project", "", "project ID (required)")
	date := func(name string, dst *time.Time) {
		flags.Func(name, "UTC date (YYYY-MM-DD)", func(s string) error { t, err := time.Parse(time.DateOnly, s); *dst = t; return err })
	}
	if command == "delete" || command == "show" {
		if command == "show" {
			flags.StringVar(&turn, "turn", "", "restrict to one turn")
		}
		flags.StringVar(&source, "source", "", "source name")
		flags.StringVar(&session, "session", "", "session ID")
	}
	var finding, text string
	var limit int
	if command == "report" || command == "review" || command == "context" {
		date("from", &opts.From)
		date("until", &opts.Until)
		if command != "context" {
			flags.IntVar(&opts.Min, "min", 2, "minimum occurrences")
		}
		switch command {
		case "context":
			opts.Min = 1
			flags.IntVar(&limit, "limit", 6, "maximum contextual examples (1-50)")
			flags.StringVar(&pattern, "pattern", "", "report pattern ID")
			flags.StringVar(&text, "text", "", "literal text in a request or reply")
		case "report":
			date("compare-from", &opts.CompareFrom)
			date("compare-until", &opts.CompareUntil)
			flags.StringVar(&opts.Format, "format", "markdown", "markdown or json")
		case "review":
			flags.StringVar(&finding, "finding", "", "manually review an agent finding")
			flags.StringVar(&coach, "coach", "", "trusted external dialogue program; receives review evidence")
			flags.StringVar(&pattern, "pattern", "", "discuss only this report pattern ID")
		}
	}
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || !action.ValidID(opts.Project) {
		return errors.New("supply --project ID and flags only")
	}
	switch command {
	case "mcp":
		return server(db, opts.Project).Run(ctx, &mcp.StdioTransport{})
	case "findings":
		items, err := db.Findings(opts.Project)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(items)
	case "delete":
		if !action.ValidSource(source) || !action.ValidID(session) {
			return errors.New("supply --source and --session")
		}
		return db.Delete(opts.Project, source, session)
	case "clear-annotations":
		return db.ClearAnnotations(opts.Project)
	case "clear-reviews":
		return db.ClearReviews(opts.Project)
	case "history", "brief":
		history, err := db.History(opts.Project)
		if err != nil {
			return err
		}
		if command == "brief" {
			return json.NewEncoder(out).Encode(skill.Brief(history))
		}
		return json.NewEncoder(out).Encode(history)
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
	if opts.Min < 1 || (!opts.Until.IsZero() && !opts.From.Before(opts.Until)) || opts.CompareFrom.IsZero() != opts.CompareUntil.IsZero() || (!opts.CompareFrom.IsZero() && !opts.CompareFrom.Before(opts.CompareUntil)) {
		return errors.New("use positive --min and increasing date ranges; supply both comparison dates")
	}
	if command == "context" {
		packet, err := loadContext(db, opts, pattern, text, limit)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(packet)
	}
	if command == "report" {
		report, err := action.AnalyzeStream(func(visit func(action.Event) error) error {
			return db.ScanEvents(opts.Project, time.Time{}, time.Time{}, visit)
		}, opts)
		if err != nil {
			return err
		}
		return report.Write(out, opts.Format)
	}
	var summary string
	if finding != "" {
		if pattern != "" {
			return errors.New("choose one pattern or finding")
		}
		notes, err := db.Findings(opts.Project)
		if err != nil {
			return err
		}
		for _, f := range notes {
			if f.ID == finding {
				pattern = f.ID
				summary = f.Analyst + " - " + f.Observation
				if f.Hypothesis != "" {
					summary += " | Hypothesis: " + f.Hypothesis
				}
				if f.Experiment != "" {
					summary += " | Proposed experiment: " + f.Experiment
				}
				if f.Evaluation != "" {
					summary += " | Evaluation: " + f.Evaluation
				}
				break
			}
		}
		if summary == "" {
			return errors.New("unknown finding")
		}
	}
	var events []action.Event
	var err error
	if finding != "" {
		err = db.ScanEvents(opts.Project, opts.From, opts.Until, func(e action.Event) error {
			if e.Type == action.User {
				events = append(events, action.Event{Project: e.Project, Type: e.Type, Time: e.Time})
			}
			return nil
		})
	} else {
		events, err = db.Events(opts.Project)
	}
	if err != nil && !(command == "review" && pattern != "" && errors.Is(err, store.ErrNoEvents)) {
		return err
	}
	if command == "review" {
		history, err := db.History(opts.Project)
		if err != nil {
			return err
		}
		return action.Review(ctx, events, history, action.ReviewOptions{ReportOptions: opts, Coach: coach, Pattern: pattern, Finding: summary, Save: db.SaveDecision}, in, out)
	}
	return errors.New("unknown project command")
}
