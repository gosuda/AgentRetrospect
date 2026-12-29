package store

import (
	"errors"
	"strings"
	"time"

	"github.com/cockroachdb/pebble/v2"
	"github.com/gosuda/AgentRetrospect/action"
)

// SearchText is a host-generated retrieval aid, not transcript content.
type SearchText struct {
	Ref  EventRef `json:"ref"`
	Text string   `json:"search_text" jsonschema:"Concise English paraphrase for retrieval"`
}

func searchTextKey(e action.Event) []byte {
	return key("search-text", e.Project, e.Source, e.Session, e.ID)
}

func loadSearchText(db pebble.Reader, e *action.Event) error {
	if e.Type == action.UsageOnly {
		return nil
	}
	_, err := get(db, searchTextKey(*e), &e.SearchText)
	return err
}

func saveHint(b *pebble.Batch, index *indexWriter, e action.Event, k []byte, text string) (bool, error) {
	text = strings.TrimSpace(text)
	if e.Type == action.UsageOnly || text == "" || len(text) > 1024 {
		return false, errors.New("search_text requires a visible message and 1-1024 bytes")
	}
	dest := searchTextKey(e)
	var existing string
	if found, err := get(b, dest, &existing); err != nil || found {
		return false, err
	}
	text = action.Redact(text)
	if err := put(b, dest, text); err != nil {
		return false, err
	}
	if index != nil {
		if err := index.addText(b, k, text); err != nil {
			return false, err
		}
	}
	return true, put(b, key("has-search-text", e.Project), true)
}

// SaveSearchText backfills existing messages without changing their event IDs,
// replay equality or original text. Retrying a batch leaves prior hints intact.
func (s Store) SaveSearchText(project string, items []SearchText) (int, error) {
	if !action.ValidID(project) || len(items) == 0 || len(items) > 50 {
		return 0, errors.New("provide 1-50 English search texts")
	}
	added := 0
	err := s.update(func(b *pebble.Batch) error {
		index, err := openIndex(b, project)
		if err != nil {
			return err
		}
		for _, item := range items {
			ref := item.Ref
			k := key("event", project, ref.Source, ref.Session, ref.ID)
			var row record
			ok, err := get(b, k, &row)
			if err != nil {
				return err
			}
			if !ok || row.Turn != ref.Turn || row.Type == action.UsageOnly {
				return errors.New("search text requires a visible message in this project")
			}
			saved, err := saveHint(b, index, row.Event, k, item.Text)
			if err != nil {
				return err
			}
			if saved {
				added++
			}
		}
		if added > 0 && index != nil {
			return index.finish(b)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return added, nil
}

func (s Store) scanWithText(project string, from, until time.Time, visit func(action.Event) error) error {
	var checked, enabled bool
	return s.scanTimeline(project, from, until, func(db *pebble.DB, e action.Event) error {
		if !checked {
			if _, err := get(db, key("has-search-text", project), &enabled); err != nil {
				return err
			}
			checked = true
		}
		if enabled {
			if err := loadSearchText(db, &e); err != nil {
				return err
			}
		}
		return visit(e)
	})
}
