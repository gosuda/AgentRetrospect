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

func TestScanTermsAndScanSessionIntegrity(t *testing.T) {
	s, items := searchFixture(t, 50)
	items[5].Content = "keep v1 fallback for external webhook clients"
	items[12].Content = "keep v1 fallback internally"
	items[19].Content = "external webhook retry"
	items[19].Session = "target"
	items[25].Content = "폴백 유지 및 외부 웹훅 호환성"
	items[25].Session = "target"
	if _, err := s.Import("demo", "", items); err != nil {
		t.Fatal(err)
	}
	var hits []string
	err := s.ScanTerms("app", time.Time{}, time.Time{}, []string{"v1 fallback", "webhook"}, false, func(e action.Event) error {
		if regexp.MustCompile(`(?i)v1 fallback`).MatchString(e.Content) && regexp.MustCompile(`(?i)webhook`).MatchString(e.Content) {
			hits = append(hits, e.ID)
		}
		return nil
	})
	if err != nil || !slices.Equal(hits, []string{"5"}) {
		t.Fatalf("ScanTerms got %v, err=%v", hits, err)
	}
	var sessionHits []string
	err = s.ScanSession("app", "demo", "target", items[19].Time, items[25].Time, func(e action.Event) error {
		sessionHits = append(sessionHits, e.ID)
		return nil
	})
	if err != nil || !slices.Equal(sessionHits, []string{"19"}) {
		t.Fatalf("ScanSession got %v, err=%v", sessionHits, err)
	}
	if err := s.ScanSession("", "demo", "target", time.Time{}, time.Time{}, func(action.Event) error { return nil }); err == nil {
		t.Fatal("accepted empty project in ScanSession")
	}
}

func TestDecisionRecallBeforeLimit(t *testing.T) {
	s, items := searchFixture(t, 1)
	if _, err := s.Import("demo", "", items); err != nil {
		t.Fatal(err)
	}
	input := NoteInput{
		Text:     "Retain the wrapper",
		Evidence: []EventRef{{Source: "demo", Session: "chat", Turn: "0", ID: "0"}},
		Decision: &Decision{
			Topic:          "leases",
			Rationale:      "Owns rollback",
			Outcome:        "재연결 confirmed",
			UnverifiedRefs: []string{"https://github.com/example/project/pull/7"},
		},
	}
	first, err := s.SaveNote("app", input)
	if err != nil {
		t.Fatal(err)
	}
	input.Decision.Outcome = "Unknown"
	if _, err := s.SaveNote("app", input); err != nil {
		t.Fatal(err)
	}
	hits, err := s.NotesFiltered("app", "", time.Time{}, time.Time{}, 1, "LEASE", "wrapper", "rollBACK", "재연결", "/pull/7")
	if err != nil || len(hits) != 1 || hits[0].ID != first.ID {
		t.Fatalf("newer unrelated outcome displaced decision: %+v %v", hits, err)
	}
	if hits, err := s.NotesFiltered("app", "", time.Time{}, time.Time{}, 1, "session_id"); err != nil || len(hits) != 0 {
		t.Fatalf("matched internal metadata: %+v %v", hits, err)
	}
}

func TestWordAndPrefixSearchIndexIntegrity(t *testing.T) {
	s, items := searchFixture(t, 80)
	items[4].Content = "switch npm scripts to workspace build"
	items[9].Content = "use pnpm workspace lockfile"
	items[15].Content = "review PR #14 before release"
	items[18].Content = "project 140 uses v14"
	items[24].Content = "API v2 적용하고 통합 테스트했습니다"
	items[29].Content = "단위테스트 통과 및 폴백을 유지"
	items[35].Content = "migration completed cleanly"
	if _, err := s.Import("demo", "", items); err != nil {
		t.Fatal(err)
	}

	queryHits := func(inputs ...string) []string {
		t.Helper()
		q, err := ParseWords(inputs...)
		if err != nil {
			t.Fatalf("ParseWords(%q): %v", inputs, err)
		}
		var got []string
		err = s.ScanWords("app", time.Time{}, time.Time{}, q, false, func(e action.Event) error {
			if q.Index(e.Content) >= 0 {
				got = append(got, e.ID)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	if got := queryHits("npm"); !slices.Equal(got, []string{"4"}) {
		t.Fatalf("npm matched %v, want [4]", got)
	}
	if got := queryHits("PR 14"); !slices.Equal(got, []string{"15"}) {
		t.Fatalf("PR 14 matched %v, want [15]", got)
	}
	if got := queryHits("테스트* API", "v2 적용*"); !slices.Equal(got, []string{"24"}) {
		t.Fatalf("Korean prefix + multi-input matched %v, want [24]", got)
	}
	if got := queryHits("폴백*"); !slices.Equal(got, []string{"29"}) {
		t.Fatalf("폴백* matched %v, want [29]", got)
	}
	if got := queryHits("migrat*"); !slices.Equal(got, []string{"35"}) {
		t.Fatalf("migrat* matched %v, want [35]", got)
	}
	for _, invalid := range [][]string{
		nil,
		{""},
		{"---"},
		{"pnpm", "   ---   "},
		{"w1 w2 w3 w4 w5 w6 w7 w8 w9 w10 w11 w12 w13 w14 w15 w16 w17"},
	} {
		if _, err := ParseWords(invalid...); err == nil {
			t.Fatalf("accepted invalid word query %q", invalid)
		}
	}
}

func TestNoteMissingEvidenceAndSingleNoteDelete(t *testing.T) {
	s, items := searchFixture(t, 2)
	items[1].Session = " doomed "
	items[1].Session = "doomed"
	if _, err := s.Import("demo", "", items); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Notes(""); err == nil {
		t.Fatal("accepted empty project in Notes")
	}
	first, err := s.SaveNote("app", NoteInput{
		Text: "spans two sessions",
		Evidence: []EventRef{
			{Source: "demo", Session: "chat", Turn: "0", ID: "0"},
			{Source: "demo", Session: "doomed", Turn: "1", ID: "1"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.SaveNote("app", NoteInput{
		Text:     "surviving note",
		Evidence: []EventRef{{Source: "demo", Session: "chat", Turn: "0", ID: "0"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Delete("app", "demo", "doomed"); err != nil {
		t.Fatal(err)
	}
	notes, err := s.Notes("app")
	if err != nil || len(notes) != 2 || len(notes[0].MissingEvidence) != 1 || notes[0].MissingEvidence[0].Session != "doomed" || len(notes[1].MissingEvidence) != 0 {
		t.Fatalf("missing_evidence mismatch: %+v %v", notes, err)
	}
	limited, err := s.NotesFiltered("app", "", time.Time{}, time.Time{}, 1)
	if err != nil || len(limited) != 1 || limited[0].ID != second.ID {
		t.Fatalf("limit failed: %+v %v", limited, err)
	}
	third, err := s.SaveNote("app", NoteInput{
		Text:     "latest note",
		Evidence: []EventRef{{Source: "demo", Session: "chat", Turn: "0", ID: "0"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	twoLatest, err := s.NotesFiltered("app", "", time.Time{}, time.Time{}, 2)
	if err != nil || len(twoLatest) != 2 || twoLatest[0].ID != second.ID || twoLatest[1].ID != third.ID {
		t.Fatalf("reverse limit order failed: %+v %v", twoLatest, err)
	}
	windowed, err := s.NotesFiltered("app", "", first.At, third.At, 1)
	if err != nil || len(windowed) != 1 || windowed[0].ID != second.ID {
		t.Fatalf("bounded window + limit failed: %+v %v", windowed, err)
	}
	if _, err := s.NotesFiltered("app", "", time.Time{}, time.Time{}, -1); err == nil {
		t.Fatal("accepted negative note limit")
	}
	if _, err := s.NotesFiltered("app", "", time.Time{}, time.Time{}, 501); err == nil {
		t.Fatal("accepted note limit > 500")
	}
	if err := s.DeleteNote("app", "note-does-not-exist"); err == nil {
		t.Fatal("deleted non-existent note")
	}
	if err := s.DeleteNote("app", first.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteNote("app", third.ID); err != nil {
		t.Fatal(err)
	}
	remaining, err := s.Notes("app")
	if err != nil || len(remaining) != 1 || remaining[0].ID != second.ID {
		t.Fatalf("unexpected remaining notes: %+v %v", remaining, err)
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
