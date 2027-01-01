package store

import (
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gosuda/AgentRetrospect/action"
)

var errInvalidWordQuery = errors.New("use 1-16 distinct words or numbers; append * for prefix matching")

func wordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r)
}

// Use the same Unicode word boundaries for indexing and verification. Return
// UTF-8 byte offsets so previews can open near the first matched term.
func wordsIn(text string, yield func(int, string) bool) {
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		if !wordRune(r) {
			i += size
			continue
		}
		start := i
		i += size
		for i < len(text) {
			r, size = utf8.DecodeRuneInString(text[i:])
			if !wordRune(r) {
				break
			}
			i += size
		}
		if !yield(start, text[start:i]) {
			return
		}
	}
}

func foldWord(word string) string {
	var b strings.Builder
	b.Grow(len(word))
	for _, r := range word {
		b.WriteRune(foldRune(r))
	}
	return b.String()
}

func fnvBucket(base int, s string) int {
	var h uint64 = 14695981039346656037
	for i := range len(s) {
		h ^= uint64(s[i])
		h *= 1099511628211
	}
	return base + int(h%buckets)
}

// Exact-word and word-prefix buckets stay disjoint from trigram buckets.
func wordBucket(folded string) int   { return fnvBucket(buckets, folded) }
func prefixBucket(folded string) int { return fnvBucket(2*buckets, folded) }

func indexWord(word string, set func(int) bool) bool {
	folded := foldWord(word)
	if !set(wordBucket(folded)) {
		return false
	}
	_, first := utf8.DecodeRuneInString(folded)
	if !set(prefixBucket(folded[:first])) {
		return false
	}
	if len(folded) > first {
		_, second := utf8.DecodeRuneInString(folded[first:])
		if !set(prefixBucket(folded[:first+second])) {
			return false
		}
	}
	return true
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
		if tr != foldRune(wr) {
			return false
		}
		ti += tsize
		wi += wsize
	}
	return t.prefix || wi == len(w)
}

type WordQuery struct{ terms []wordTerm }

func ParseWords(inputs ...string) (WordQuery, error) {
	if len(inputs) == 0 {
		return WordQuery{}, errInvalidWordQuery
	}
	var q WordQuery
	for _, text := range inputs {
		if !utf8.ValidString(text) {
			return WordQuery{}, errInvalidWordQuery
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
					prefix = next != '*' && !wordRune(next)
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
			return WordQuery{}, errInvalidWordQuery
		}
	}
	return q, nil
}

// Index returns -1 unless every term matches a word in text, in any order.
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

func (s Store) ScanWords(project string, from, until time.Time, words WordQuery, context bool, visit func(action.Event) error) error {
	var grams []int
	add := func(g int) {
		for _, existing := range grams {
			if existing == g {
				return
			}
		}
		grams = append(grams, g)
	}
	for _, term := range words.terms {
		if !term.prefix {
			add(wordBucket(term.folded))
			continue
		}
		_, first := utf8.DecodeRuneInString(term.folded)
		if len(term.folded) == first {
			add(prefixBucket(term.folded))
			continue
		}
		_, second := utf8.DecodeRuneInString(term.folded[first:])
		add(prefixBucket(term.folded[:first+second]))
		last := -1
		seen := 0
		trigrams(term.folded, func(g int) bool {
			if seen == 0 {
				add(g)
			}
			last = g
			seen++
			return true
		})
		if seen > 1 {
			add(last)
		}
	}
	return s.scanPostings(project, from, until, grams, context, visit)
}
