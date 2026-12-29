package store

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/cockroachdb/pebble/v2"
	"github.com/gosuda/AgentRetrospect/action"
)

func searchFixture(t testing.TB, n int) (Store, []action.Event) {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Configure("enable", "demo"); err != nil {
		t.Fatal(err)
	}
	items := make([]action.Event, n)
	for i := range items {
		id := strconv.Itoa(i)
		items[i] = action.Event{Version: 1, Project: "app", Source: "demo", Session: "chat", Turn: id, ID: id, Time: time.Unix(int64(i), 0).UTC(), Type: action.User, Content: "ordinary request about the build configuration and test results " + id}
	}
	return s, items
}

func TestSearchIndexLifecycle(t *testing.T) {
	s, items := searchFixture(t, pageDocs+5)
	const query = "sKσ.한글+"
	items[0].Content = "ſKς.한글+"
	items[1].Content = "ſkΣ.한글+"
	items[1].Session = "other"
	items[2].Content = "skσ.한글+"
	items[2].Project = "another"
	items[3].Content = "SKσ.한글+"
	items[3].Time = items[0].Time
	items[pageDocs].Content = "sKΣ.한글+"
	items[pageDocs+1].Content = query
	items[pageDocs+2].Content = query
	items[pageDocs+2].Time = items[0].Time
	items[pageDocs+3].Content = query
	items[pageDocs+4].Content = query
	insert := func(rows []action.Event) {
		t.Helper()
		if _, err := s.Import("demo", "", rows); err != nil {
			t.Fatal(err)
		}
	}
	check := func(until time.Time, want ...string) {
		t.Helper()
		var got []string
		visited := 0
		match := regexp.MustCompile("(?i)" + regexp.QuoteMeta(query))
		err := s.ScanCandidates("app", time.Time{}, until, query, false, func(e action.Event) error {
			visited++
			if match.MatchString(e.Content) {
				got = append(got, e.ID)
			}
			return nil
		})
		if err != nil || !slices.Equal(got, want) || visited > 20 {
			t.Fatalf("got %v want %v visited %d: %v", got, want, visited, err)
		}
	}
	insert(items[:pageDocs-1])
	check(time.Time{}, "0", "3", "1")
	insert(items[pageDocs-1:])
	insert(items[pageDocs-1:])
	check(items[1].Time, "0", "3", "4098")
	check(time.Time{}, "0", "3", "4098", "1", "4096", "4097", "4099", "4100")
	if err := s.Delete("app", "demo", "other"); err != nil {
		t.Fatal(err)
	}
	insert(items[1:2])
	check(time.Time{}, "0", "3", "4098", "4096", "4097", "4099", "4100")
}

func TestUnicodeWordsPrefixAndUpgrade(t *testing.T) {
	s, items := searchFixture(t, 100)
	items[0].Content = "테스트만 하고 커밋하지 마 (PR #14)"
	items[1].Content = "api.v2 변경을 적용했습니다; pnpm 사용"
	items[2].Content = "ſKς.한글+ project 140 npm"
	items[3].Content = "currently testing **commit** foo*bar"
	items[3].Session = "other"
	if _, err := s.Import("demo", "", items); err != nil {
		t.Fatal(err)
	}
	// Simulate an older trigram-only index marker to verify automatic upgrade.
	if err := s.update(func(b *pebble.Batch) error {
		return put(b, key(searchVersion, "app", "count"), len(items))
	}); err != nil {
		t.Fatal(err)
	}
	check := func(query string, want ...string) {
		t.Helper()
		q, err := ParseWords(query)
		if err != nil {
			t.Fatal(query, err)
		}
		var got []string
		err = s.ScanWords("app", time.Time{}, time.Time{}, q, false, func(e action.Event) error {
			if q.Index(e.Content) >= 0 {
				got = append(got, e.ID)
			}
			return nil
		})
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("%q: got %v, want %v (err=%v)", query, got, want, err)
		}
	}
	check("커밋* 테스트*", "0")
	check("14 pr", "0")
	check("PR 14", "0")
	check("적용* v2 API", "1")
	check("pnpm", "1")
	check("npm", "2")
	check("npm*", "2")
	check("sKσ 한글", "2")
	check("sk* 한글*", "2")
	check("test* testing", "3")
	check("testing test*", "3")
	check("**commit** bar foo", "3")
	check("commit", "3")
	// Broad query (>10% of project) must fall back cleanly to ordered scan.
	var all []string
	for i := 4; i < 100; i++ {
		all = append(all, strconv.Itoa(i))
	}
	check("ordinary build*", all...)
	if err := s.Delete("app", "demo", "other"); err != nil {
		t.Fatal(err)
	}
	check("test* commit")
	check("커밋* 테스트*", "0")
}

func TestScanSessionMatchesTimelineWindow(t *testing.T) {
	s, items := searchFixture(t, 6)
	items[1].Session = "target"
	items[2].Session = "target"
	items[4].Session = "target"
	if _, err := s.Import("demo", "", items); err != nil {
		t.Fatal(err)
	}
	var got []string
	err := s.ScanSession("app", "demo", "target", items[2].Time, items[4].Time, func(e action.Event) error {
		got = append(got, e.ID)
		return nil
	})
	if err != nil || !slices.Equal(got, []string{"2"}) {
		t.Fatalf("got %v, err=%v", got, err)
	}
	if err := s.ScanSession("app", "demo", "missing", time.Time{}, time.Time{}, func(action.Event) error {
		t.Fatal("visited missing session")
		return nil
	}); err != ErrNoEvents {
		t.Fatalf("expected ErrNoEvents, got %v", err)
	}
}

func BenchmarkLiteralSearch(b *testing.B) {
	s, items := searchFixture(b, 20000)
	const text = "rare.lockfile"
	for i := 999; i < len(items); i += 2000 {
		items[i].Content = text
	}
	if _, err := s.Import("demo", "", items); err != nil {
		b.Fatal(err)
	}
	match := regexp.MustCompile("(?i)" + regexp.QuoteMeta(text))
	search := func(t *testing.B, index, context bool) {
		t.Helper()
		n := 0
		visit := func(e action.Event) error {
			if match.MatchString(e.Content) {
				n++
			}
			return nil
		}
		var err error
		if index {
			err = s.ScanCandidates("app", time.Time{}, time.Time{}, text, context, visit)
		} else {
			err = s.ScanEvents("app", time.Time{}, time.Time{}, visit)
		}
		if err != nil || n != 10 {
			t.Fatalf("%d matches: %v", n, err)
		}
	}
	search(b, false, false)
	search(b, true, true)
	for _, mode := range []struct{ index, context bool }{{false, false}, {true, false}, {true, true}} {
		b.Run(fmt.Sprintf("index=%t/context=%t", mode.index, mode.context), func(b *testing.B) {
			for b.Loop() {
				search(b, mode.index, mode.context)
			}
		})
	}
}
