package perfbaseline

import (
	"context"
	"reflect"
	"testing"
)

func TestCleanupUsesDescendantFirstOrder(t *testing.T) {
	tree := map[string][]node{
		"":       {{ID: "folder", Type: "folder"}, {ID: "root-file", Type: "file"}},
		"folder": {{ID: "nested", Type: "folder"}, {ID: "file", Type: "file"}},
		"nested": {{ID: "leaf", Type: "file"}},
	}
	list := func(_ context.Context, parent string) ([]node, error) { return tree[parent], nil }
	ids, e := cleanupOrder(context.Background(), list)
	if e != nil || !reflect.DeepEqual(ids, []string{"leaf", "nested", "file", "folder", "root-file"}) {
		t.Fatalf("ids=%v error=%v", ids, e)
	}
	tree["nested"] = append(tree["nested"], node{ID: "folder", Type: "folder"})
	if _, e := cleanupOrder(context.Background(), list); e == nil {
		t.Fatal("cleanup accepted a repeated subtree")
	}
}
