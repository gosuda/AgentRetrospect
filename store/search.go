package store

import (
	"cmp"
	"encoding/json"
	"errors"
	"math/bits"
	"slices"
	"strconv"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/cockroachdb/pebble/v2"
	"github.com/gosuda/AgentRetrospect/action"
)

// One bit per visible message per hash bucket. Fixed-size pages bound the
// posting list rewritten by an append, even for very frequent trigrams.
const (
	searchVersion = "search-v1"
	pageDocs      = 4096
	buckets       = 4096
)

// Use the smallest rune in the regexp (?i) equivalence class. Lowercasing
// alone would miss pairs such as S/ſ and σ/ς. Collisions only add candidates.
func trigrams(text string, yield func(int) bool) {
	var a, b uint64
	n := 0
	for _, r := range text {
		if r < utf8.RuneSelf {
			if 'a' <= r && r <= 'z' {
				r -= 'a' - 'A'
			}
		} else {
			first := r
			for next := unicode.SimpleFold(first); next != first; next = unicode.SimpleFold(next) {
				r = min(r, next)
			}
		}
		c := uint64(r)
		if n >= 2 {
			x := a<<42 | b<<21 | c
			x ^= x >> 30
			x *= 0xbf58476d1ce4e5b9
			x ^= x >> 27
			if !yield(int(x & (buckets - 1))) {
				return
			}
		}
		a, b = b, c
		n++
	}
}

func postingKey(project string, page, gram int) []byte {
	return key(searchVersion, project, "g", strconv.Itoa(page), strconv.Itoa(gram))
}

func docKey(project string, id int) []byte {
	return key(searchVersion, project, "d", strconv.Itoa(id))
}

func neighborKey(r record) []byte {
	return key(searchVersion, r.Project, "s", r.Source, r.Session, stamp(r.Time), sequenceKey(r.Sequence))
}

type indexWriter struct {
	project string
	count   int
	partial bool
	page    map[int][]byte
}

func (w *indexWriter) add(b *pebble.Batch, r record, ref []byte) error {
	if r.Type == action.UsageOnly {
		return nil
	}
	if err := b.Set(neighborKey(r), ref, nil); err != nil {
		return err
	}
	return w.addText(b, ref, r.Content)
}

// Multiple postings can point to one event. candidateSet deduplicates by
// event key before ordering, so an English hint never adds another turn.
func (w *indexWriter) addText(b *pebble.Batch, ref []byte, text string) error {
	if err := b.Set(docKey(w.project, w.count), ref, nil); err != nil {
		return err
	}
	if w.page == nil {
		w.page = make(map[int][]byte)
	}
	offset := w.count % pageDocs
	set := func(g int) bool {
		p := w.page[g]
		if p == nil {
			p = make([]byte, pageDocs/8)
			w.page[g] = p
		}
		p[offset/8] |= 1 << (offset % 8)
		return true
	}
	trigrams(text, set)
	wordsIn(text, func(_ int, w string) bool { return set(wordBucket(w)) })
	w.count++
	if w.count%pageDocs == 0 {
		return w.flushPage(b)
	}
	return nil
}

func (w *indexWriter) flushPage(b *pebble.Batch) error {
	for g, p := range w.page {
		k := postingKey(w.project, (w.count-1)/pageDocs, g)
		if w.partial {
			var old []byte
			if _, err := get(b, k, &old); err != nil {
				return err
			}
			if len(old) > len(p) {
				return errors.New("invalid search posting")
			}
			for i, v := range old {
				p[i] |= v
			}
		}
		if err := put(b, k, p[:((w.count-1)%pageDocs)/8+1]); err != nil {
			return err
		}
	}
	w.page = nil
	w.partial = false
	return nil
}

func (w *indexWriter) finish(b *pebble.Batch) error {
	if err := w.flushPage(b); err != nil {
		return err
	}
	return put(b, key(searchVersion, w.project, "count-with-words"), w.count)
}

// Only projects that have used indexed search pay its write cost.
func openIndex(r pebble.Reader, project string) (*indexWriter, error) {
	w := &indexWriter{project: project}
	// A trigram-only index lacks this marker. Rebuild under the same
	// prefix so upgrades also remove old postings and document references.
	ok, err := get(r, key(searchVersion, project, "count-with-words"), &w.count)
	if !ok || err != nil {
		return nil, err
	}
	w.partial = w.count%pageDocs != 0
	return w, nil
}

// Build under the database lock with bounded batches. Publish the count only
// after the last page; a failed build is discarded before the next attempt.
func (s Store) buildIndex(project string) error {
	return s.withDB(&pebble.Options{}, func(db *pebble.DB) error {
		if existing, err := openIndex(db, project); err != nil || existing != nil {
			return err
		}
		span := bounds(searchVersion, project)
		if err := db.DeleteRange(span.LowerBound, span.UpperBound, pebble.Sync); err != nil {
			return err
		}
		w := indexWriter{project: project}
		b := db.NewIndexedBatch()
		defer b.Close()
		var enriched bool
		if _, err := get(db, key("has-search-text", project), &enriched); err != nil {
			return err
		}
		err := scan(db, []string{"event", project}, func(k, v []byte) error {
			var row record
			if json.Unmarshal(v, &row) != nil || row.Project != project {
				return errors.New("invalid stored event")
			}
			if err := w.add(b, row, k); err != nil {
				return err
			}
			if enriched {
				if err := loadSearchText(db, &row.Event); err != nil {
					return err
				}
				if row.SearchText != "" {
					if err := w.addText(b, k, row.SearchText); err != nil {
						return err
					}
				}
			}
			if b.Count() >= pageDocs*2 {
				if err := b.Commit(pebble.Sync); err != nil {
					return err
				}
				b.Reset()
			}
			return nil
		})
		if err != nil {
			return err
		}
		if err := w.finish(b); err != nil {
			return err
		}
		return b.Commit(pebble.Sync)
	})
}

// Intersect a bounded number of postings. A broad query is cheaper as an
// ordered scan than sorting and fetching most of the project by random ID.
func (w *indexWriter) candidates(db *pebble.DB, grams []int) ([]int, bool, error) {
	var ids []int
	for base := 0; base < w.count; base += pageDocs {
		var hits []byte
		for _, g := range grams {
			var posting []byte
			ok, err := get(db, postingKey(w.project, base/pageDocs, g), &posting)
			if err != nil {
				return nil, false, err
			}
			if !ok {
				hits = nil
				break
			}
			if hits == nil {
				hits = posting
				continue
			}
			hits = hits[:min(len(hits), len(posting))]
			var any byte
			for i := range hits {
				hits[i] &= posting[i]
				any |= hits[i]
			}
			if any == 0 {
				hits = nil
				break
			}
		}
		for i, v := range hits {
			for ; v != 0; v &= v - 1 {
				ids = append(ids, base+8*i+bits.TrailingZeros8(v))
				if len(ids) > max(64, w.count/10) {
					return nil, false, nil
				}
			}
		}
	}
	return ids, true, nil
}

// ScanCandidates streams a chronological superset of literal matches. The
// caller verifies the actual text and applies its source, session and role
// filters. With context, include the surrounding messages in each session.
func (s Store) ScanCandidates(project string, from, until time.Time, text string, context bool, visit func(action.Event) error) error {
	// Spread probes across the phrase so a common prefix cannot hide a
	// selective suffix. Any subset of the query's trigrams is sufficient.
	var grams []int
	if utf8.ValidString(text) {
		n := utf8.RuneCountInString(text) - 2
		step := max(1, (n+6)/7)
		i := 0
		trigrams(text, func(g int) bool {
			if (i%step == 0 || i == n-1) && !slices.Contains(grams, g) {
				grams = append(grams, g)
			}
			i++
			return true
		})
	}
	if len(grams) == 0 {
		if text == "" {
			return s.ScanEvents(project, from, until, visit)
		}
		return s.scanWithText(project, from, until, visit)
	}

	return s.scanPostings(project, from, until, grams, context, visit)
}

func (s Store) scanPostings(project string, from, until time.Time, grams []int, context bool, visit func(action.Event) error) error {
	var missing, broad bool
	read := func(db *pebble.DB) error {
		index, err := openIndex(db, project)
		if err != nil {
			return err
		}
		missing = index == nil
		if missing {
			return nil
		}
		ids, selective, err := index.candidates(db, grams)
		if err != nil {
			return err
		}
		broad = !selective
		if broad {
			return nil
		}
		return visitCandidates(db, project, ids, from, until, context, visit)
	}
	if err := s.view(read); err != nil {
		return err
	}
	if missing {
		if err := s.buildIndex(project); err != nil {
			return err
		}
		if err := s.view(read); err != nil {
			return err
		}
	}
	// A concurrent deletion can invalidate the index between build and read.
	if missing || broad {
		return s.scanWithText(project, from, until, visit)
	}
	return nil
}

type candidate struct {
	record
	covered bool // both turn boundaries already included
}

type candidateSet struct {
	db          *pebble.DB
	project     string
	from, until time.Time
	rows        map[string]*candidate
}

func (s candidateSet) load(ref []byte) (*candidate, error) {
	if hit := s.rows[string(ref)]; hit != nil {
		return hit, nil
	}
	r := new(candidate)
	found, err := get(s.db, ref, &r.record)
	if err != nil {
		return nil, err
	}
	if !found || r.Project != s.project {
		return nil, errors.New("invalid search index reference")
	}
	if r.Time.Before(s.from) || !s.until.IsZero() && !r.Time.Before(s.until) {
		return nil, nil
	}
	if err := loadSearchText(s.db, &r.Event); err != nil {
		return nil, err
	}
	s.rows[string(ref)] = r
	return r, nil
}

func visitCandidates(db *pebble.DB, project string, ids []int, from, until time.Time, context bool, visit func(action.Event) error) error {
	if len(ids) == 0 {
		return nil
	}
	set := candidateSet{db, project, from, until, make(map[string]*candidate, len(ids))}
	for _, id := range ids {
		var ref json.RawMessage
		found, err := get(db, docKey(project, id), &ref)
		if err != nil {
			return err
		}
		if !found {
			return errors.New("missing search document")
		}
		r, err := set.load(ref)
		if err != nil {
			return err
		}
		if context && r != nil && !r.covered {
			if err := set.addNeighbors(r); err != nil {
				return err
			}
		}
	}
	// Backfills and imports assign IDs in different orders. Match the
	// timeline's ordering even for late arrivals and equal timestamps.
	ordered := make([]*candidate, 0, len(set.rows))
	for _, r := range set.rows {
		ordered = append(ordered, r)
	}
	slices.SortFunc(ordered, func(a, b *candidate) int {
		if n := a.Time.Compare(b.Time); n != 0 {
			return n
		}
		if n := cmp.Compare(a.Source, b.Source); n != 0 {
			return n
		}
		if n := cmp.Compare(a.Session, b.Session); n != 0 {
			return n
		}
		return cmp.Compare(a.Sequence, b.Sequence)
	})
	for i := range ordered {
		if err := visit(ordered[i].Event); err != nil {
			return err
		}
	}
	return nil
}

// Seek within a single session rather than scanning unrelated project events.
// Include the whole turn, its preceding reply and the following request,
// including any intervening standalone replies.
func (s candidateSet) addNeighbors(hit *candidate) error {
	it, err := s.db.NewIter(bounds(searchVersion, hit.Project, "s", hit.Source, hit.Session))
	if err != nil {
		return err
	}
	defer it.Close()
	load := func() (*candidate, error) {
		ref, err := it.ValueAndErr()
		if err != nil {
			return nil, err
		}
		return s.load(ref)
	}
	pivot := neighborKey(hit.record)
	throughRequest := hit.Type == action.User
	for ok := it.SeekLT(pivot); ok; ok = it.Prev() {
		r, err := load()
		if err != nil {
			return err
		}
		if r == nil || throughRequest || r.Turn != hit.Turn || r.covered {
			break
		}
		r.covered = true
		throughRequest = r.Type == action.User
	}
	if err := it.Error(); err != nil {
		return err
	}
	for ok := it.SeekGE(pivot) && it.Next(); ok; ok = it.Next() {
		r, err := load()
		if err != nil {
			return err
		}
		if r == nil || r.Type == action.User || r.covered {
			break
		}
		r.covered = true
	}
	hit.covered = true
	return it.Error()
}
