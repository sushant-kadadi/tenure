package miner

import (
	"context"
	"testing"

	"github.com/sushant-kadadi/tenure/internal/exemplar"
	"github.com/sushant-kadadi/tenure/internal/llm"
)

func TestFilterAndCluster(t *testing.T) {
	cs := Filter([]Comment{
		{Path: "a.go", Body: "LGTM"},
		{Path: "a.go", Body: "thanks!"},
		{Path: "a.go", Body: "Please wrap this error with context so callers know which file failed."},
		{Path: "b.go", Body: "Wrap the error here too, we lose the call path otherwise."},
	})
	if len(cs) != 2 {
		t.Fatalf("filter kept %d", len(cs))
	}
	model := &llm.Scripted{Responses: map[string][]string{"mine": {
		`[{"id":"Wrap Errors","title":"Wrap errors","severity":"block","paths":["**/*.go"],"rule":"Use %w.","rationale":"Context.","support":7}]`,
	}}}
	exs, err := Cluster(context.Background(), model, "o/r", cs, 150, 10, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(exs) != 1 || exs[0].ID != "wrap-errors" || exs[0].Support != 7 || exs[0].Source != "o/r" {
		t.Fatalf("got %+v", exs)
	}
	if _, err := exemplar.Parse(exemplar.Format(exs[0])); err != nil {
		t.Fatal(err)
	}
}
