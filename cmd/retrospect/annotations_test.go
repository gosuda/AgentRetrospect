package main

import (
	"context"
	"io"
	"strings"
	"testing"
)

func TestClassificationLifecycle(t *testing.T) {
	t.Setenv("RETROSPECT_HOME", t.TempDir())
	invoke(t, "", "enable", "demo")
	load := func() { invoke(t, "", "import", "--source", "demo", "../../examples/demo.jsonl") }
	load()
	const ref = `{"source":"demo","session_id":"setup","turn_id":"t1","event_id":"u1"}`
	const item = `{"ref":` + ref + `,"labels":{"task":["setup"],"topic":["tooling","dependencies"],"stance":["replace"]}}`
	batch := func(items ...string) string { return `{"items":[` + strings.Join(items, ",") + `]}` }
	for _, invalid := range []string{item, strings.Replace(item, "u1", "a1", 1), strings.Replace(item, "t1", "t2", 1), strings.Replace(item, "stance", "unsupported", 1), strings.Replace(item, "dependencies", "tooling", 1)} {
		if run(context.Background(), []string{"annotate", "--project", "sample"}, strings.NewReader(batch(item, invalid)), io.Discard, io.Discard) == nil {
			t.Fatal("accepted invalid batch")
		}
	}
	if got := invoke(t, "", "annotations", "--project", "sample", "--topic", "tooling"); !strings.Contains(got, `"items":[]`) {
		t.Fatal(got)
	}
	if run(context.Background(), []string{"annotate", "--project", "other"}, strings.NewReader(batch(item)), io.Discard, io.Discard) == nil {
		t.Fatal("cross-project write")
	}
	save := func(v string) { invoke(t, batch(v), "annotate", "--project", "sample") }
	save(item)
	load()
	got := invoke(t, "", "trends", "--project", "sample", "--source", "demo", "--interval", "quarter", "--from", "2026-01-03", "--until", "2026-01-10", "--topic", "tooling", "--topic", "dependencies", "--task", "setup")
	for _, part := range []string{`"2026-Q1"`, `"requests":1`, `"matched":1`, `"replace":1`} {
		if !strings.Contains(got, part) {
			t.Fatal(got)
		}
	}
	if got := invoke(t, "", "annotations", "--project", "sample", "--limit", "1"); !strings.Contains(got, `"next_offset":1`) || strings.Contains(got, "u2") {
		t.Fatal(got)
	}
	save(`{"ref":` + ref + `,"labels":{"intent":["correction"]}}`)
	if got := invoke(t, "", "annotations", "--project", "sample", "--intent", "correction"); !strings.Contains(got, "u1") || strings.Contains(got, "tooling") {
		t.Fatal(got)
	}
	save(`{"ref":` + ref + `,"labels":{},"clear":true}`)
	if got := invoke(t, "", "annotations", "--project", "sample", "--unclassified"); !strings.Contains(got, "u1") {
		t.Fatal(got)
	}
	save(item)
	invoke(t, "", "delete", "--project", "sample", "--source", "demo", "--session", "setup")
	if got := invoke(t, "", "trends", "--project", "sample"); !strings.Contains(got, `"requests":1,"classified":0`) {
		t.Fatal(got)
	}
}
