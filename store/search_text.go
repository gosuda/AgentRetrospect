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
			text := strings.TrimSpace(item.Text)
			if text == "" || len(text) > 1024 {
				return errors.New("search_text must be 1-1024 bytes")
			}
			k := key("event", project, ref.Source, ref.Session, ref.ID)
			var row record
			ok, err := get(b, k, &row)
			if err != nil {
				return err
			}
			if !ok || row.Turn != ref.Turn || row.Type == action.UsageOnly {
				return errors.New("search text requires a visible message in this project")
			}
			dest := searchTextKey(row.Event)
			var existing string
			if found, err := get(b, dest, &existing); err != nil {
				return err
			} else if found {
				continue
			}
			text = action.Redact(text)
			if err := put(b, dest, text); err != nil {
				return err
			}
			if index != nil {
				if err := index.addText(b, k, text); err != nil {
					return err
				}
			}
			added++
		}
		if added == 0 {
			return nil
		}
		if index != nil {
			if err := index.finish(b); err != nil {
				return err
			}
		}
		return put(b, key("has-search-text", project), true)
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
