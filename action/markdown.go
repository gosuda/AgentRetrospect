package action

import (
	"bufio"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode"
)

// Keep excerpts readable without splitting UTF-8, exposing control sequences,
// or allowing a prompt to add headings, raw HTML, links or images.
func excerpt(s string) string {
	var b strings.Builder
	n := 0
	space := false
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) || unicode.In(r, unicode.Cf) {
			space = n > 0
			continue
		}
		if n == 160 {
			b.WriteRune('…')
			break
		}
		if space {
			b.WriteByte(' ')
			space = false
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

var markdownEscapes = strings.NewReplacer(
	`\`, `\\`, "`", "\\`", "*", `\*`, "_", `\_`, "~", `\~`, "|", `\|`,
	"[", `\[`, "]", `\]`, "(", `\(`, ")", `\)`, "!", `\!`, "#", `\#`,
	"&", "&amp;", "<", "&lt;", ">", "&gt;", ":", `\:`, "@", `\@`,
)

func md(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) {
			return ' '
		}
		return r
	}, s)
	return markdownEscapes.Replace(s)
}

func bound(t time.Time) string {
	if t.IsZero() {
		return "open"
	}
	return t.Format(time.RFC3339Nano)
}

func tokenLabel(t *tokens) string {
	if t == nil {
		return "not recorded"
	}
	return fmt.Sprintf("%s (%s)", quantity(t.Tokens, "token"), quantity(t.Turns, "turn"))
}

func quantity[N int | int64](n N, name string) string {
	if n != 1 {
		name += "s"
	}
	return fmt.Sprintf("%d %s", n, name)
}

func writeWindow(w io.Writer, label string, period *window) {
	u := period.Usage
	fmt.Fprintf(w, "**%s** `%s` to `%s` (exclusive)\n\n", label, bound(period.From), bound(period.Until))
	for _, origin := range slices.Sorted(maps.Keys(period.TimeOrigins)) {
		fmt.Fprintf(w, "- Event times (%s): %d\n", md(origin), period.TimeOrigins[origin])
	}
	fmt.Fprintf(w, "- Assistant turns: %d\n- Measured: %s\n- Estimated: %s\n- Unknown usage: %s\n\n", u.Turns, tokenLabel(u.Measured), tokenLabel(u.Estimated), quantity(u.UnknownTurns, "turn"))
}

func writeFrequency(w io.Writer, label string, f Frequency) {
	n := 0
	for _, sessions := range f.Sessions {
		n += len(sessions)
	}
	fmt.Fprintf(w, "- **%s:** %s, %s, %s\n", label, quantity(f.Count, "occurrence"), quantity(len(f.Sources), "source"), quantity(n, "session"))
	for _, source := range slices.Sorted(maps.Keys(f.Sources)) {
		fmt.Fprintf(w, "  - Source %s (%d), sessions: ", md(source), f.Sources[source])
		sessions := f.Sessions[source]
		for i, id := range slices.Sorted(maps.Keys(sessions)) {
			if i != 0 {
				fmt.Fprint(w, ", ")
			}
			fmt.Fprintf(w, "%s (%d)", md(id), sessions[id])
		}
		fmt.Fprintln(w)
	}
}

func (r *Report) markdown(out io.Writer) error {
	w := bufio.NewWriter(out)
	fmt.Fprintf(w, "# Retrospective: %s\n\n", md(r.Project))
	writeWindow(w, "Current", &r.Current)
	if r.Comparison != nil {
		writeWindow(w, "Comparison", r.Comparison)
	}
	fmt.Fprintf(w, "%s\n\n## Patterns\n\n", r.Note)
	if len(r.Patterns) == 0 {
		fmt.Fprintf(w, "No pattern reached %d occurrences in a window.\n", r.Min)
		return w.Flush()
	}
	for i, p := range r.Patterns {
		fmt.Fprintf(w, "### %d. %s: %s\n\n", i+1, p.Kind, md(p.Evidence[0].Excerpt))
		writeFrequency(w, "Current", p.Current)
		if p.Comparison != nil {
			writeFrequency(w, "Comparison", *p.Comparison)
		}
		fmt.Fprintf(w, "\n**Suggestion:** %s\n\nEvidence:", md(p.Suggestion))
		for j, e := range p.Evidence {
			fmt.Fprintf(w, " [%d.%d %s](#%s)", i+1, j+1, e.Window, e.Anchor)
		}
		fmt.Fprint(w, "\n\n")
	}
	fmt.Fprint(w, "## Evidence\n\n")
	for i, p := range r.Patterns {
		for j, e := range p.Evidence {
			fmt.Fprintf(w, "<a id=\"%s\"></a>\n\n**%d.%d** (%s) · %s · source: %s · session: %s · turn: %s\n\n", e.Anchor, i+1, j+1, e.Window, bound(e.Time), md(e.Source), md(e.Session), md(e.Turn))
			fmt.Fprintf(w, "> Excerpt: %s\n\n", md(e.Excerpt))
		}
	}
	return w.Flush()
}

// Preview returns a bounded excerpt for agent exploration.
func Preview(e Event) Event {
	e.Content = excerpt(e.Content)
	return e
}
