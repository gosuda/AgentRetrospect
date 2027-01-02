package store

import (
	"encoding/json"
	"errors"
	"slices"

	"github.com/cockroachdb/pebble/v2"
	"github.com/gosuda/AgentRetrospect/action"
)

// PrivateMount contains routing metadata, never the member's rule text.
type PrivateMount struct {
	Project string
	User    string
	Vault   string
	Traits  []string
}

func (s Store) SetPrivateMount(dir string, m PrivateMount) error {
	return s.update(func(b *pebble.Batch) error {
		return put(b, key("private-mount", dir), m)
	})
}

func (s Store) PrivateMount(dir string) (PrivateMount, error) {
	var m PrivateMount
	err := s.view(func(db *pebble.DB) error {
		_, err := get(db, key("private-mount", dir), &m)
		return err
	})
	return m, err
}

type Workspace struct {
	Project string `json:"project"`
	Path    string `json:"path"`
	Remote  string `json:"remote,omitempty"`
}

func (s Store) Workspaces() ([]Workspace, error) {
	entries := []Workspace{}
	err := s.view(func(db *pebble.DB) error {
		return scan(db, []string{"workspace"}, func(_, v []byte) error {
			var item Workspace
			if err := json.Unmarshal(v, &item); err != nil {
				return err
			}
			entries = append(entries, item)
			return nil
		})
	})
	return entries, err
}

func (s Store) Register(w Workspace, alias bool) error {
	if !action.ValidID(w.Path) || !action.ValidID(w.Project) || w.Remote != "" && !action.ValidID(w.Remote) {
		return errors.New("invalid workspace mapping")
	}
	return s.update(func(b *pebble.Batch) error {
		var existing Workspace
		found, err := get(b, key("workspace", w.Path), &existing)
		if err != nil {
			return err
		}
		if found && existing.Project != w.Project {
			return errors.New("workspace is already mapped to a different project")
		}
		if alias {
			var registered bool
			if _, err := get(b, key("registered", w.Project), &registered); err != nil {
				return err
			}
			if !registered {
				return errors.New("register the project first")
			}
		}
		if err := put(b, key("registered", w.Project), true); err != nil {
			return err
		}
		return put(b, key("workspace", w.Path), w)
	})
}

func (w Workspace) Candidates(entries []Workspace) []string {
	var ids []string
	for _, entry := range entries {
		if w.Remote != "" && entry.Remote == w.Remote && !slices.Contains(ids, entry.Project) {
			ids = append(ids, entry.Project)
		}
	}
	slices.Sort(ids)
	return ids
}
