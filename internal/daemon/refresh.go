package daemon

import (
	"sync"

	"github.com/beastgotfried/witherdb/internal/app"
)

// A root has one queue slot. Remove it before the scan so a concurrent write
// schedules another pass instead of losing the last update.
type refreshQueue struct {
	mu       sync.Mutex
	roots    chan string
	projects map[string]app.Project
}

func newRefreshQueue(size int) *refreshQueue {
	return &refreshQueue{roots: make(chan string, size), projects: make(map[string]app.Project)}
}

func (q *refreshQueue) add(p app.Project)   { q.enqueue(p, false) }
func (q *refreshQueue) retry(p app.Project) { q.enqueue(p, true) }

func (q *refreshQueue) enqueue(p app.Project, retry bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if _, queued := q.projects[p.Root]; queued {
		if retry {
			return
		}
	} else {
		select {
		case q.roots <- p.Root:
		default:
			return
		}
	}
	q.projects[p.Root] = p
}

func (q *refreshQueue) take(root string) app.Project {
	q.mu.Lock()
	defer q.mu.Unlock()
	p := q.projects[root]
	delete(q.projects, root)
	return p
}
