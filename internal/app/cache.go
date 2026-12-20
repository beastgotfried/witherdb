package app

import (
	"container/list"
	"context"
	"strconv"
	"sync"
	"time"

	"github.com/beastgotfried/witherdb/internal/gate"
	"golang.org/x/sync/singleflight"
)

type receiptCache struct {
	mu      sync.Mutex
	entries map[string]*list.Element
	lru     list.List
	loads   singleflight.Group
}

type cachedReceipt struct {
	key     string
	receipt gate.Receipt
	expires time.Time
}

func (c *receiptCache) get(key string) (gate.Receipt, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.entries[key]; e != nil {
		v := e.Value.(cachedReceipt)
		if time.Now().Before(v.expires) {
			c.lru.MoveToFront(e)
			return v.receipt, true
		}
		c.lru.Remove(e)
		delete(c.entries, key)
	}
	return gate.Receipt{}, false
}

func (c *receiptCache) put(key string, r gate.Receipt) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]*list.Element)
	}
	if e := c.entries[key]; e != nil {
		c.lru.Remove(e)
	}
	if c.lru.Len() >= 1024 {
		old := c.lru.Back()
		delete(c.entries, old.Value.(cachedReceipt).key)
		c.lru.Remove(old)
	}
	ttl := time.Minute
	if r.ID == "" {
		ttl = 250 * time.Millisecond
	}
	c.entries[key] = c.lru.PushFront(cachedReceipt{key, r, time.Now().Add(ttl)})
}

func (s *Service) currentReceipt(ctx context.Context, p Project, fp string) (gate.Receipt, int64, error) {
	var epoch int64
	if err := s.DB.QueryRowContext(ctx, `SELECT head_seq FROM branches WHERE project_id=$1 AND name=$2 AND state='ACTIVE'`, p.ID, p.Branch).Scan(&epoch); err != nil {
		return gate.Receipt{}, 0, err
	}
	key := p.ID + "\x00" + p.Branch + "\x00" + strconv.FormatInt(epoch, 10) + "\x00" + fp
	if r, ok := s.cache.get(key); ok {
		return r, epoch, nil
	}
	ch := s.cache.loads.DoChan(key, func() (any, error) {
		if r, ok := s.cache.get(key); ok {
			return r, nil
		}
		r, err := s.receipt(ctx, p, fp)
		if err == nil {
			s.cache.put(key, r)
		}
		return r, err
	})
	select {
	case <-ctx.Done():
		return gate.Receipt{}, 0, ctx.Err()
	case result := <-ch:
		if result.Err != nil {
			return gate.Receipt{}, 0, result.Err
		}
		return result.Val.(gate.Receipt), epoch, nil
	}
}
