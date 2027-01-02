package core

import (
	"errors"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var errInvalidWords = errors.New("use 1-16 distinct words or numbers; append * for prefix matching")

func FoldRune(r rune) rune {
	if r < utf8.RuneSelf {
		if 'a' <= r && r <= 'z' {
			return r - ('a' - 'A')
		}
		return r
	}
	first := r
	for next := unicode.SimpleFold(first); next != first; next = unicode.SimpleFold(next) {
		r = min(r, next)
	}
	return r
}

func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r)
}

func wordsIn(text string, yield func(at int, word string) bool) {
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		if !isWordRune(r) {
			i += size
			continue
		}
		start := i
		i += size
		for i < len(text) {
			r, size = utf8.DecodeRuneInString(text[i:])
			if !isWordRune(r) {
				break
			}
			i += size
		}
		if !yield(start, text[start:i]) {
			return
		}
	}
}

func foldWord(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		b.WriteRune(FoldRune(r))
	}
	return b.String()
}

type wordTerm struct {
	folded string
	prefix bool
}

func (t wordTerm) matches(w string) bool {
	ti, wi := 0, 0
	for ti < len(t.folded) {
		if wi >= len(w) {
			return false
		}
		tr, tsize := utf8.DecodeRuneInString(t.folded[ti:])
		wr, wsize := utf8.DecodeRuneInString(w[wi:])
		if tr != FoldRune(wr) {
			return false
		}
		ti += tsize
		wi += wsize
	}
	return t.prefix || wi == len(w)
}

// WordQuery matches up to 16 unordered Unicode words or stem* prefixes.
type WordQuery struct {
	terms []wordTerm
}

func ParseWords(inputs ...string) (WordQuery, error) {
	if len(inputs) == 0 {
		return WordQuery{}, errInvalidWords
	}
	var q WordQuery
	for _, text := range inputs {
		if !utf8.ValidString(text) {
			return WordQuery{}, errInvalidWords
		}
		inInput := 0
		overflow := false
		wordsIn(text, func(at int, w string) bool {
			inInput++
			end := at + len(w)
			prefix := false
			if end < len(text) && text[end] == '*' && (at == 0 || text[at-1] != '*') {
				if end+1 == len(text) {
					prefix = true
				} else {
					next, _ := utf8.DecodeRuneInString(text[end+1:])
					prefix = next != '*' && !isWordRune(next)
				}
			}
			folded := foldWord(w)
			for i := range q.terms {
				if q.terms[i].folded == folded {
					if !prefix {
						q.terms[i].prefix = false
					}
					return true
				}
			}
			if len(q.terms) >= 16 {
				overflow = true
				return false
			}
			q.terms = append(q.terms, wordTerm{folded: folded, prefix: prefix})
			return true
		})
		if inInput == 0 || overflow {
			return WordQuery{}, errInvalidWords
		}
	}
	return q, nil
}

func (q WordQuery) Index(text string) int {
	if len(q.terms) == 0 {
		return -1
	}
	remaining := (1 << len(q.terms)) - 1
	first := -1
	wordsIn(text, func(at int, w string) bool {
		for i, term := range q.terms {
			if remaining&(1<<i) != 0 && term.matches(w) {
				if first < 0 {
					first = at
				}
				remaining &^= 1 << i
			}
		}
		return remaining != 0
	})
	if remaining != 0 {
		return -1
	}
	return first
}

func CompileLiterals(terms []string) ([]*regexp.Regexp, error) {
	if len(terms) > 16 {
		return nil, errors.New("use at most 16 search terms")
	}
	out := make([]*regexp.Regexp, 0, len(terms))
	for _, t := range terms {
		if strings.TrimSpace(t) == "" {
			return nil, errors.New("search term must not be empty")
		}
		re, err := regexp.Compile("(?i)" + regexp.QuoteMeta(t))
		if err != nil {
			return nil, errors.New("invalid literal search term")
		}
		out = append(out, re)
	}
	return out, nil
}

// Excerpt produces a single-line bounded preview stripped of control characters.
func Excerpt(s string) string {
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

func PreviewAt(e Event, start int) Event {
	if start < 0 || start > len(e.Content) {
		start = 0
	}
	for range 48 {
		if start == 0 {
			break
		}
		_, size := utf8.DecodeLastRuneInString(e.Content[:start])
		start -= size
	}
	e.Content = Excerpt(e.Content[start:])
	if start > 0 {
		e.Content = "…" + e.Content
	}
	return e
}
