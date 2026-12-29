package store

import (
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gosuda/AgentRetrospect/action"
)

func wordByte(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9'
}

// Use the same boundaries for indexing and verification. Return byte offsets
// so the original UTF-8 preview can start near the first matched term.
func wordsIn(text string, yield func(int, string) bool) {
	for i := 0; i < len(text); {
		if !wordByte(text[i]) {
			i++
			continue
		}
		start := i
		for i < len(text) && wordByte(text[i]) {
			i++
		}
		if !yield(start, text[start:i]) {
			return
		}
	}
}

// Token buckets are disjoint from trigram buckets. Hits are always verified.
func wordBucket(word string) int {
	var h uint32 = 2166136261
	for i := range len(word) {
		c := word[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		h = (h ^ uint32(c)) * 16777619
	}
	return buckets + int(h%(buckets))
}

type WordQuery struct{ terms []string }

func ParseWords(text string) (WordQuery, error) {
	var q WordQuery
	if len(text) == utf8.RuneCountInString(text) {
		wordsIn(text, func(_ int, w string) bool {
			w = strings.ToLower(w)
			if !slices.Contains(q.terms, w) {
				q.terms = append(q.terms, w)
			}
			return len(q.terms) <= 16
		})
	}
	if len(q.terms) == 0 || len(q.terms) > 16 {
		return WordQuery{}, errors.New("use 1-16 distinct ASCII words or numbers; omit words for literal search")
	}
	return q, nil
}

// Index returns -1 unless all words occur in the same field, in any order.
func (q WordQuery) Index(text string) int {
	remaining := (1 << len(q.terms)) - 1
	first := -1
	wordsIn(text, func(at int, w string) bool {
		for i, term := range q.terms {
			if remaining&(1<<i) != 0 && strings.EqualFold(term, w) {
				if first < 0 {
					first = at
				}
				remaining &^= 1 << i
				break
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
	grams := make([]int, len(words.terms))
	for i, w := range words.terms {
		grams[i] = wordBucket(w)
	}
	return s.scanPostings(project, from, until, grams, context, visit)
}

func (s Store) ScanPending(project string, from, until time.Time, visit func(action.Event) error) error {
	return s.scanWithText(project, from, until, func(e action.Event) error {
		if e.Type != action.UsageOnly && e.SearchText == "" {
			return visit(e)
		}
		return nil
	})
}
