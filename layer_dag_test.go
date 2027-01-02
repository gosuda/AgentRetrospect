package retrospect_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const modulePath = "github.com/gosuda/AgentRetrospect"

// allowedInternalImports enforces the 3-layer acyclic architecture:
//   - L0 (core): zero internal or third-party dependencies.
//   - L1 siblings (ingest, local, vault): import ONLY core; zero lateral imports.
//   - L2 (cmd/retrospect): composition root importing core, ingest, local, vault.
var allowedInternalImports = map[string][]string{
	"core":           {},
	"ingest":         {"core"},
	"local":          {"core"},
	"vault":          {"core"},
	"cmd/retrospect": {"core", "ingest", "local", "vault"},
}

func TestLayerDAG(t *testing.T) {
	fset := token.NewFileSet()
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "testdata" || name == "artifacts" || name == "docs" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		relDir := filepath.ToSlash(filepath.Dir(path))
		if relDir == "." {
			return nil
		}
		allowed, known := allowedInternalImports[relDir]
		if !known {
			t.Errorf("unexpected Go package directory %q outside approved 3-layer DAG", relDir)
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		isTest := strings.HasSuffix(path, "_test.go")
		for _, imp := range file.Imports {
			pkg := strings.Trim(imp.Path.Value, `"`)
			if relDir == "core" && !isTest && strings.Contains(pkg, ".") {
				t.Errorf("%s imports third-party package %q; core must remain pure Go stdlib", path, pkg)
			}
			after, internal := strings.CutPrefix(pkg, modulePath+"/")
			if !internal {
				continue
			}
			if isTest && after == relDir {
				continue
			}
			if !slices.Contains(allowed, after) {
				t.Errorf("layer violation: %s (%s) imports %s (allowed: %v)", path, relDir, after, allowed)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
