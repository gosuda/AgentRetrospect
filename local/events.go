package local

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gosuda/AgentRetrospect/core"
)

type StoredEvent struct {
	Seq int `json:"seq"`
	core.Event
}

type Counts struct {
	Added     int `json:"added"`
	Duplicate int `json:"duplicate"`
	Skipped   int `json:"skipped"`
}

type SessionInfo struct {
	Project string `json:"project_id"`
	Source  string `json:"source"`
	ID      string `json:"session_id"`
	Events  int    `json:"events"`
}

// AppendEvents normalizes, deduplicates, and appends events to per-project
// JSONL files under the writer lock.
func (s Store) AppendEvents(source, projectOverride string, allowedProjects []string, items []core.Event) (Counts, error) {
	var counts Counts
	if !core.ValidSource(source) {
		return counts, errors.New("invalid source name")
	}
	err := core.WithFileLock(s.lockPath(), 5*time.Second, func() error {
		st, err := s.ReadState()
		if err != nil {
			return err
		}
		if !slices.Contains(st.EnabledSources, source) {
			return ErrSourceDisabled
		}
		excluded := map[string]bool{}
		for _, b := range st.Bindings {
			if b.Exclude {
				excluded[b.Project] = true
				excluded[core.PathKey(b.Path)] = true
			}
		}

		type projState struct {
			existing map[[2]string]StoredEvent
			maxSeq   int
			appends  []StoredEvent
		}
		loaded := map[string]*projState{}
		getProj := func(pid string) (*projState, error) {
			if ps := loaded[pid]; ps != nil {
				return ps, nil
			}
			rows, err := readEventFile(s.projectEventsPath(pid), true)
			if err != nil {
				return nil, err
			}
			ps := &projState{existing: make(map[[2]string]StoredEvent, len(rows))}
			for _, r := range rows {
				ps.existing[[2]string{r.Source + "\x00" + r.Session, r.ID}] = r
				if r.Seq > ps.maxSeq {
					ps.maxSeq = r.Seq
				}
			}
			loaded[pid] = ps
			return ps, nil
		}

		for i, e := range items {
			target := projectOverride
			if target == "" && e.Workspace != "" {
				if b, ok := ResolveBinding(st.Bindings, e.Workspace); ok {
					if b.Exclude {
						counts.Skipped++
						continue
					}
					target = b.Project
				}
			}
			if excluded[target] || excluded[e.Project] || (e.Workspace != "" && excluded[core.PathKey(e.Workspace)]) {
				counts.Skipped++
				continue
			}
			if err := e.Normalize(source, target); err != nil {
				return fmt.Errorf("item %d: %w", i+1, err)
			}
			if excluded[e.Project] || (len(allowedProjects) > 0 && !slices.Contains(allowedProjects, e.Project)) {
				counts.Skipped++
				continue
			}
			if st.DeletedSessions[sessionKey(e.Project, e.Source, e.Session)] {
				counts.Skipped++
				continue
			}
			ps, err := getProj(e.Project)
			if err != nil {
				return err
			}
			ek := [2]string{e.Source + "\x00" + e.Session, e.ID}
			if prev, exists := ps.existing[ek]; exists {
				if !core.SameEvent(prev.Event, e) {
					return fmt.Errorf("item %d: event ID %q reused with conflicting payload", i+1, e.ID)
				}
				counts.Duplicate++
				continue
			}
			ps.maxSeq++
			row := StoredEvent{Seq: ps.maxSeq, Event: e}
			ps.existing[ek] = row
			ps.appends = append(ps.appends, row)
			counts.Added++
		}

		for pid, ps := range loaded {
			if len(ps.appends) == 0 {
				continue
			}
			var buf bytes.Buffer
			enc := json.NewEncoder(&buf)
			enc.SetEscapeHTML(false)
			for _, row := range ps.appends {
				if err := enc.Encode(row); err != nil {
					return err
				}
			}
			if err := appendLinesSynced(s.projectEventsPath(pid), buf.Bytes()); err != nil {
				return err
			}
		}
		return nil
	})
	return counts, err
}

func appendLinesSynced(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(data)
	var syncErr error
	if writeErr == nil {
		syncErr = f.Sync()
	}
	closeErr := f.Close()
	return errors.Join(writeErr, syncErr, closeErr)
}

// DeleteSession physically removes all stored events for (project, source, session),
// records a tombstone against re-import, and cascades observation deletion.
func (s Store) DeleteSession(project, source, session string) error {
	if !core.ValidID(project) || !core.ValidSource(source) || !core.ValidID(session) {
		return errors.New("invalid project, source, or session ID")
	}
	return core.WithFileLock(s.lockPath(), 5*time.Second, func() error {
		st, err := s.ReadState()
		if err != nil {
			return err
		}
		rows, err := s.readProjectRows(project)
		if err != nil {
			return err
		}
		var kept []StoredEvent
		removed := 0
		for _, r := range rows {
			if r.Source == source && r.Session == session {
				removed++
				continue
			}
			kept = append(kept, r)
		}
		if removed == 0 {
			return errors.New("unknown session")
		}
		p := s.projectEventsPath(project)
		if len(kept) == 0 {
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
				return err
			}
		} else {
			var buf bytes.Buffer
			enc := json.NewEncoder(&buf)
			enc.SetEscapeHTML(false)
			for _, r := range kept {
				if err := enc.Encode(r); err != nil {
					return err
				}
			}
			if err := core.WriteAtomic(p, buf.Bytes(), 0600); err != nil {
				return err
			}
		}
		st.DeletedSessions[sessionKey(project, source, session)] = true
		for k, obs := range st.Observations {
			if obs.Project == project && obs.Source == source && obs.Session == session {
				delete(st.Observations, k)
			}
		}
		raw, err := json.MarshalIndent(st, "", "  ")
		if err != nil {
			return err
		}
		return core.WriteAtomic(s.statePath(), append(raw, '\n'), 0600)
	})
}

func (s Store) readProjectRows(project string) ([]StoredEvent, error) {
	rows, err := readEventFile(s.projectEventsPath(project), false)
	if err != nil {
		return nil, err
	}
	sortStoredEvents(rows)
	return rows, nil
}

// Only the writer holding state.lock can distinguish an interrupted append
// from one in progress. Reuse the validated boundary from the deduplication read.
func readEventFile(path string, repairTail bool) ([]StoredEvent, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rows, end, err := parseCompleteJSONLines(path, raw, 0, nil)
	if err != nil {
		return nil, err
	}
	if repairTail && end < int64(len(raw)) {
		if err := os.Truncate(path, end); err != nil {
			return nil, err
		}
	}
	return rows, nil
}

// Only a newline commits a row. Never advance the checkpoint past a bad row.
func parseCompleteJSONLines(path string, raw []byte, offset int64, rows []StoredEvent) ([]StoredEvent, int64, error) {
	for {
		nl := bytes.IndexByte(raw, '\n')
		if nl < 0 {
			return rows, offset, nil
		}
		row, err := decodeStoredEvent(path, raw[:nl], offset)
		if err != nil {
			return nil, 0, err
		}
		rows = append(rows, row)
		raw = raw[nl+1:]
		offset += int64(nl + 1)
	}
}

func decodeStoredEvent(path string, line []byte, offset int64) (StoredEvent, error) {
	var row StoredEvent
	if err := json.Unmarshal(line, &row); err != nil {
		return row, fmt.Errorf("%s: corrupt event at byte %d: %w", path, offset, err)
	}
	if row.Seq <= 0 || row.Project == "" || row.Source == "" || row.Session == "" ||
		row.Turn == "" || row.ID == "" || row.Time.IsZero() || row.Origin == "" {
		return row, fmt.Errorf("%s: missing event fields at byte %d", path, offset)
	}
	return row, nil
}

func sortStoredEvents(rows []StoredEvent) {
	slices.SortFunc(rows, func(a, b StoredEvent) int {
		return cmp.Or(
			a.Time.Compare(b.Time),
			strings.Compare(a.Source, b.Source),
			strings.Compare(a.Session, b.Session),
			cmp.Compare(a.Seq, b.Seq),
		)
	})
}

// ListProjects returns all distinct project IDs that currently have stored events.
func (s Store) ListProjects() ([]string, error) {
	entries, err := os.ReadDir(s.projectsDir())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var projects []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}
		project, err := firstEventProject(filepath.Join(s.projectsDir(), entry.Name()))
		if errors.Is(err, os.ErrNotExist) {
			continue // The last session was deleted after ReadDir.
		}
		if err != nil {
			return nil, err
		}
		if project != "" && !slices.Contains(projects, project) {
			projects = append(projects, project)
		}
	}
	slices.Sort(projects)
	return projects, nil
}

func firstEventProject(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	line, err := bufio.NewReader(f).ReadBytes('\n')
	if err == io.EOF {
		return "", nil // No committed rows yet.
	}
	if err != nil {
		return "", err
	}
	row, err := decodeStoredEvent(path, line, 0)
	return row.Project, err
}

func (s Store) AllSessions() ([]SessionInfo, error) {
	projects, err := s.ListProjects()
	if err != nil {
		return nil, err
	}
	var out []SessionInfo
	for _, p := range projects {
		rows, err := s.readProjectRows(p)
		if err != nil {
			return nil, err
		}
		idx := map[[2]string]int{}
		for _, r := range rows {
			k := [2]string{r.Source, r.Session}
			if pos, ok := idx[k]; ok {
				out[pos].Events++
			} else {
				idx[k] = len(out)
				out = append(out, SessionInfo{Project: p, Source: r.Source, ID: r.Session, Events: 1})
			}
		}
	}
	return out, nil
}

// Cache maintains a thread-safe incremental offset cache over per-project JSONL
// files so long-lived MCP servers answer queries in sub-millisecond memory scans.
type Cache struct {
	store Store
	mu    sync.Mutex
	items map[string]*cachedProject
}

type cachedProject struct {
	info   os.FileInfo
	offset int64
	rows   []StoredEvent
}

func NewCache(store Store) *Cache {
	return &Cache{store: store, items: map[string]*cachedProject{}}
}

func (c *Cache) Events(project string) ([]core.Event, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	rows, err := c.storedRows(project)
	if err != nil {
		return nil, err
	}
	out := make([]core.Event, len(rows))
	for i := range rows {
		out[i] = rows[i].Event
	}
	return out, nil
}

// The caller holds c.mu while using the returned cache slice.
func (c *Cache) storedRows(project string) ([]StoredEvent, error) {
	p := c.store.projectEventsPath(project)
	f, err := os.Open(p)
	if errors.Is(err, os.ErrNotExist) {
		delete(c.items, project)
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}

	// DeleteSession replaces the file. Even a larger file can be a new
	// generation, so compare the identity of the handle we actually read.
	var rows []StoredEvent
	var offset int64
	if cur := c.items[project]; cur != nil && os.SameFile(cur.info, info) {
		if info.Size() == cur.offset && info.ModTime().Equal(cur.info.ModTime()) {
			return cur.rows, nil
		}
		if info.Size() > cur.offset {
			rows, offset = cur.rows, cur.offset
		}
	}

	raw := make([]byte, info.Size()-offset)
	if _, err := f.ReadAt(raw, offset); err != nil {
		return nil, fmt.Errorf("%s: read events at byte %d: %w", p, offset, err)
	}
	rows, end, err := parseCompleteJSONLines(p, raw, offset, rows)
	if err != nil {
		return nil, err
	}
	if end > offset {
		sortStoredEvents(rows)
	}
	c.items[project] = &cachedProject{info: info, offset: end, rows: rows}
	return rows, nil
}

func (s Store) Events(project string) ([]core.Event, error) {
	rows, err := s.readProjectRows(project)
	if err != nil {
		return nil, err
	}
	out := make([]core.Event, len(rows))
	for i := range rows {
		out[i] = rows[i].Event
	}
	return out, nil
}

// VerifyCitations checks supporting citations and counterexamples against local
// events, requiring at least one OriginHuman request (or an OriginAgent finding
// carrying a concrete Proof note when staging).
func (s Store) VerifyCitations(defaultProject string, allowProofOnly bool, citations, counterexamples []core.Citation) ([]core.Citation, []core.Citation, error) {
	if len(citations) == 0 || len(citations) > core.MaxCitations {
		return nil, nil, fmt.Errorf("supply 1-%d citations", core.MaxCitations)
	}
	if len(citations)+len(counterexamples) > core.MaxCitations {
		return nil, nil, fmt.Errorf("total citations must not exceed %d", core.MaxCitations)
	}
	byProj := map[string]map[[3]string]core.Event{}
	loadProj := func(pid string) (map[[3]string]core.Event, error) {
		if m := byProj[pid]; m != nil {
			return m, nil
		}
		rows, err := s.readProjectRows(pid)
		if err != nil {
			return nil, err
		}
		m := make(map[[3]string]core.Event, len(rows))
		for _, r := range rows {
			m[[3]string{r.Source, r.Session, r.ID}] = r.Event
		}
		byProj[pid] = m
		return m, nil
	}

	seen := map[[5]string]bool{}
	resolveOne := func(c core.Citation) (core.Citation, core.Event, error) {
		if strings.TrimSpace(c.Project) == "" {
			c.Project = defaultProject
		}
		if !core.ValidID(c.Project) || !core.ValidSource(c.Source) || !core.ValidID(c.Session) || !core.ValidID(c.Turn) || !core.ValidID(c.EventID) {
			return core.Citation{}, core.Event{}, errors.New("invalid citation fields")
		}
		c.Proof = core.Redact(strings.Join(strings.Fields(c.Proof), " "))
		if len(c.Proof) > 512 {
			return core.Citation{}, core.Event{}, errors.New("citation proof exceeds 512 bytes")
		}
		k := [5]string{c.Project, c.Source, c.Session, c.Turn, c.EventID}
		if seen[k] {
			return core.Citation{}, core.Event{}, errors.New("duplicate citation reference")
		}
		seen[k] = true
		events, err := loadProj(c.Project)
		if err != nil {
			return core.Citation{}, core.Event{}, err
		}
		ev, ok := events[[3]string{c.Source, c.Session, c.EventID}]
		if !ok || ev.Turn != c.Turn || ev.Origin == core.OriginUsage {
			return core.Citation{}, core.Event{}, fmt.Errorf("citation %s/%s/%s does not match a visible message in %s", c.Source, c.Session, c.EventID, c.Project)
		}
		return c, ev, nil
	}

	outCit := make([]core.Citation, len(citations))
	var hasHuman, hasProvedAgent bool
	for i, c := range citations {
		res, ev, err := resolveOne(c)
		if err != nil {
			return nil, nil, err
		}
		hasHuman = hasHuman || ev.Origin == core.OriginHuman
		hasProvedAgent = hasProvedAgent || (ev.Origin == core.OriginAgent && res.Proof != "")
		outCit[i] = res
	}
	if !hasHuman && !hasProvedAgent {
		return nil, nil, errors.New("citations require at least one human request or an agent verifier catch with proof")
	}
	if !hasHuman && !allowProofOnly {
		return nil, nil, errors.New("proof-only verifier citations must be staged and reviewed before activation")
	}
	var outCounter []core.Citation
	if len(counterexamples) > 0 {
		outCounter = make([]core.Citation, len(counterexamples))
		for i, c := range counterexamples {
			res, _, err := resolveOne(c)
			if err != nil {
				return nil, nil, err
			}
			outCounter[i] = res
		}
	}
	return outCit, outCounter, nil
}
