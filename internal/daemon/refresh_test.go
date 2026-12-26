package daemon

import (
	"testing"
	"time"

	"github.com/beastgotfried/witherdb/internal/app"
)

func TestRefreshOrderAndCoalescing(t *testing.T) {
	q := newRefreshQueue(2)
	q.add(app.Project{ID: "first", Root: "a"})
	q.add(app.Project{ID: "updated", Root: "a"})
	q.add(app.Project{ID: "second", Root: "b"})
	done := make(chan struct{})
	go func() { q.add(app.Project{ID: "overflow", Root: "c"}); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("a full queue blocked a hook")
	}
	take := func() string {
		t.Helper()
		select {
		case root := <-q.roots:
			return q.take(root).ID
		default:
			t.Fatal("lost refresh")
			return ""
		}
	}
	if take() != "updated" {
		t.Fatal("stale project or priority inversion")
	}
	q.add(app.Project{ID: "new write during sync", Root: "a"})
	q.retry(app.Project{ID: "old worktree", Root: "a"})
	if take() != "second" || take() != "new write during sync" || len(q.roots) != 0 {
		t.Fatal("duplicate refresh or starvation")
	}
}
