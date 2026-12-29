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
	fmt.Fprintf(w, "- Sessions: %d\n- Requests: %d\n- Replies: %d\n", period.Sessions, period.Requests, period.Replies)
	for _, origin := range slices.Sorted(maps.Keys(period.TimeOrigins)) {
		fmt.Fprintf(w, "- Event times (%s): %d\n", md(origin), period.TimeOrigins[origin])
	}
	fmt.Fprintf(w, "- Assistant turns: %d\n- Measured: %s\n- Estimated: %s\n- Unknown usage: %s\n", u.Turns, tokenLabel(u.Measured), tokenLabel(u.Estimated), quantity(u.UnknownTurns, "turn"))
	for _, src := range slices.Sorted(maps.Keys(period.Sources)) {
		s := period.Sources[src]
		fmt.Fprintf(w, "- Source (%s): %s, %s, %s, %s\n", md(src), quantity(s.Sessions, "session"), quantity(s.Requests, "request"), quantity(s.Replies, "reply"), quantity(s.Usage.Turns, "assistant turn"))
	}
	for _, model := range slices.Sorted(maps.Keys(period.Models)) {
		mu := period.Models[model]
		fmt.Fprintf(w, "- Model (%s): %s, measured %s, estimated %s, unknown %s\n", md(model), quantity(mu.Turns, "turn"), tokenLabel(mu.Measured), tokenLabel(mu.Estimated), quantity(mu.UnknownTurns, "turn"))
	}
	fmt.Fprintln(w)
}

func (r *Report) markdown(out io.Writer) error {
	w := bufio.NewWriter(out)
	fmt.Fprintf(w, "# Retrospective: %s\n\n", md(r.Project))
	writeWindow(w, "Current", &r.Current)
	if r.Comparison != nil {
		writeWindow(w, "Comparison", r.Comparison)
	}
	fmt.Fprintln(w, r.Note)
	return w.Flush()
}

// Preview returns a bounded excerpt for agent exploration.
func Preview(e Event) Event {
	e.Content = excerpt(e.Content)
	return e
}
