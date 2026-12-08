package history

import (
	"context"
	"testing"
)

func TestRound2Task6ReadBatchRespectsHasMoreFalse(t *testing.T) {
	r := &readerFor{pages: map[string]Page{
		"":     {Sessions: []Record{{ID: "only", Title: "miss"}}, HasMore: false, NextCursor: "stale-cursor"},
		"stale-cursor": {Sessions: []Record{{ID: "should-not-read", Title: "needle"}}, HasMore: false},
	}}
	res := ReadBatch(context.Background(), r.fetch, Request{Query: "needle"})
	if r.reads != 1 {
		t.Fatalf("reads = %d, want 1 (must stop when HasMore is false)", r.reads)
	}
	if !res.Exhausted {
		t.Fatal("Exhausted = false, want true when HasMore is false")
	}
	if res.Cursor != "" {
		t.Fatalf("Cursor = %q, want empty when exhausted", res.Cursor)
	}
}
