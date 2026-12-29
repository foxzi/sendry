package queue

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestListDLQNewestFirst(t *testing.T) {
	s, err := NewBoltStorage(filepath.Join(t.TempDir(), "q.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	for _, id := range []string{"b", "c", "a"} {
		if err := s.MoveToDLQ(ctx, &Message{ID: id}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
	}
	msgs, err := s.ListDLQ(ctx, 2, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 || msgs[0].ID != "a" || msgs[1].ID != "c" {
		t.Errorf("got %v, want the last failed: a, c", msgs)
	}
}
