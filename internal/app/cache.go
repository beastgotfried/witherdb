package app

import (
	"container/list"
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"time"

	"github.com/beastgotfried/witherdb/internal/gate"
	"golang.org/x/sync/singleflight"
)

const cacheBytes = 8 << 20

type cache[T any] struct {
	mu           sync.Mutex
	entries      map[string]*list.Element
	lru          list.List
	bytes        int
	hits, misses atomic.Uint64
	loads        singleflight.Group
}

type entry struct {
	key     string
	data    []byte
	expires time.Time
}

func (c *cache[T]) remove(e *list.Element) {
	v := e.Value.(entry)
	c.lru.Remove(e)
	delete(c.entries, v.key)
	c.bytes -= len(v.key) + len(v.data)
}

func (c *cache[T]) get(key string) []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.entries[key]; e != nil {
		v := e.Value.(entry)
		if time.Now().Before(v.expires) {
			c.lru.MoveToFront(e)
			return v.data
		}
		c.remove(e)
	}
	return nil
}

func (c *cache[T]) put(key string, data []byte, ttl time.Duration) {
	size := len(key) + len(data)
	if size > cacheBytes/4 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]*list.Element)
	}
	if e := c.entries[key]; e != nil {
		c.remove(e)
	}
	for c.lru.Len() >= 1024 || c.bytes+size > cacheBytes {
		c.remove(c.lru.Back())
	}
	c.bytes += size
	c.entries[key] = c.lru.PushFront(entry{key, data, time.Now().Add(ttl)})
}

// Cache immutable bytes. Each caller must apply its own worktree freshness check.
func (c *cache[T]) load(ctx context.Context, key string, fetch func() (T, time.Duration, error)) (T, error) {
	var value T
	data := c.get(key)
	if data == nil {
		c.misses.Add(1)
		ch := c.loads.DoChan(key, func() (any, error) {
			if d := c.get(key); d != nil {
				return d, nil
			}
			v, ttl, err := fetch()
			if err != nil {
				return nil, err
			}
			b, err := json.Marshal(v)
			if err == nil {
				c.put(key, b, ttl)
			}
			return b, err
		})
		select {
		case <-ctx.Done():
			return value, ctx.Err()
		case result := <-ch:
			if result.Err != nil {
				return value, result.Err
			}
			data = result.Val.([]byte)
		}
	} else {
		c.hits.Add(1)
	}
	err := json.Unmarshal(data, &value)
	return value, err
}

func (s *Service) currentReceipt(ctx context.Context, p Project, fp string) (gate.Receipt, int64, error) {
	var epoch int64
	if err := s.DB.QueryRowContext(ctx, `SELECT head_seq FROM branches WHERE project_id=$1 AND name=$2 AND state='ACTIVE'`, p.ID, p.Branch).Scan(&epoch); err != nil {
		return gate.Receipt{}, 0, err
	}
	key, _ := json.Marshal([]any{p.ID, p.Branch, epoch, fp})
	r, err := s.receipts.load(ctx, string(key), func() (gate.Receipt, time.Duration, error) {
		r, err := s.receipt(ctx, p, fp)
		ttl := time.Minute
		if r.ID == "" {
			ttl = 250 * time.Millisecond
		}
		return r, ttl, err
	})
	return r, epoch, err
}

func (s *Service) CacheStats() (uint64, uint64) {
	return s.receipts.hits.Load() + s.queries.hits.Load() + s.verdicts.hits.Load(), s.receipts.misses.Load() + s.queries.misses.Load() + s.verdicts.misses.Load()
}
