package store

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"testing"
	"time"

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

func TestEnglishSearchTextLifecycle(t *testing.T) {
	s, items := searchFixture(t, 2)
	items[0].Content = "이 캐시가 꼭 필요한가요?"
	items[1].Session = "other"
	if _, err := s.Import("demo", "", items); err != nil {
		t.Fatal(err)
	}
	hint := SearchText{EventRef{"demo", "chat", "0", "0"}, "Is this cache necessary?"}
	bad := hint
	bad.Ref.Turn = "wrong"
	if _, err := s.SaveSearchText("app", []SearchText{hint, bad}); err == nil {
		t.Fatal("accepted wrong turn")
	}
	check := func(term string, want int) {
		t.Helper()
		n := 0
		err := s.ScanCandidates("app", time.Time{}, time.Time{}, term, false, func(e action.Event) error {
			if e.SearchText == hint.Text && e.Content == items[0].Content {
				n++
			}
			return nil
		})
		if err != nil || n != want {
			t.Fatal(term, n, err)
		}
	}
	check("cache", 0)
	if n, err := s.SaveSearchText("app", []SearchText{hint}); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	check("cache", 1)
	check("Is", 1)
	if c, err := s.Import("demo", "", items); err != nil || c.Duplicate != 2 {
		t.Fatal(c, err)
	}
	if err := s.Delete("app", "demo", "other"); err != nil {
		t.Fatal(err)
	}
	check("cache", 1)
	if err := s.Delete("app", "demo", "chat"); err != nil {
		t.Fatal(err)
	}
	check("cache", 0)
}

func TestWordsAfterIndexAndBroadFallback(t *testing.T) {
	s, rows := searchFixture(t, 100)
	if _, err := s.Import("demo", "", rows); err != nil {
		t.Fatal(err)
	}
	check := func(text string, want int) {
		t.Helper()
		q, err := ParseWords(text)
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		err = s.ScanWords("app", time.Time{}, time.Time{}, q, false, func(e action.Event) error {
			if q.Index(e.Content) >= 0 || q.Index(e.SearchText) >= 0 {
				count++
			}
			return nil
		})
		if err != nil || count != want {
			t.Fatalf("%q: %d matches, want %d: %v", text, count, want, err)
		}
	}
	check("ci fix", 0)
	for i := range rows {
		rows[i].SearchText = "request fix CI failure"
	}
	if _, err := s.Import("demo", "", rows); err != nil {
		t.Fatal(err)
	}
	check("ci fix", 100)
	check("FIX request fix CI", 100)
	check("requesting", 0)
	check("ordinary CI", 0)
	check("ordinary request", 100)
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
