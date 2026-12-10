// Package engine implements the Webtile Track backend. This file keeps the bounded pool of open
// per-repository stores with reference counts. A store is opened outside the pool lock, with one open
// in flight per repository, and a store evicted while an operation still uses it stays addressable
// until that operation releases it, so that a concurrent acquire re-leases the same open store.
package engine

import (
	"errors"
	"log/slog"
	"sync"

	"github.com/webtile-oss/track/internal/store"
	"github.com/webtile-oss/track/internal/terr"
)

// pooledStore is one open repository store and the number of operations that currently hold it.
type pooledStore struct {
	id      string
	st      *store.SQLiteStore
	refs    int
	doomed  bool
	lastUse uint64
}

// openCall is one in-flight open of a repository store. Callers that wait for the same repository
// block on done and then read err.
type openCall struct {
	done chan struct{}
	err  error
}

// storePool keeps at most max repository stores open and evicts the least recently used one first.
// Entries that are evicted while leased move to draining, keyed by repository ID, until their last
// release. It is safe for concurrent use.
type storePool struct {
	mu       sync.Mutex
	max      int
	tick     uint64
	entries  map[string]*pooledStore
	draining map[string]*pooledStore
	opening  map[string]*openCall
	closed   bool
	logger   *slog.Logger
}

// newStorePool returns an empty pool that keeps at most max stores open.
func newStorePool(maxOpen int, logger *slog.Logger) *storePool {
	return &storePool{
		max:      maxOpen,
		entries:  make(map[string]*pooledStore),
		draining: make(map[string]*pooledStore),
		opening:  make(map[string]*openCall),
		logger:   logger,
	}
}

// acquire returns the pooled store for id with one reference taken. A pooled store is reused, and a store
// that was evicted while still leased is revived in place. Otherwise open runs with the pool lock released,
// so opening one repository, which can take a while, never stalls operations on other repositories. Concurrent
// acquires of an unpooled repository share one open: the first caller opens, and the others wait for its result.
func (p *storePool) acquire(id string, open func() (*store.SQLiteStore, error)) (*pooledStore, error) {
	p.mu.Lock()
	for {
		if p.closed {
			p.mu.Unlock()
			return nil, terr.New(terr.CodeStoreUnavailable, "webtile-track backend is closed")
		}
		p.tick++
		if e, ok := p.entries[id]; ok {
			e.refs++
			e.lastUse = p.tick
			p.mu.Unlock()
			return e, nil
		}
		if e, ok := p.draining[id]; ok {
			delete(p.draining, id)
			e.doomed = false
			e.refs++
			e.lastUse = p.tick
			p.entries[id] = e
			p.evictLocked()
			p.mu.Unlock()
			return e, nil
		}
		call, pending := p.opening[id]
		if !pending {
			break
		}
		p.mu.Unlock()
		<-call.done
		if call.err != nil {
			return nil, call.err
		}
		p.mu.Lock()
	}

	call := &openCall{done: make(chan struct{})}
	p.opening[id] = call
	p.mu.Unlock()

	st, err := open()

	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.opening, id)
	if err == nil && p.closed {
		if closeErr := st.Close(); closeErr != nil {
			p.logger.Warn("close repository store opened after pool close", "repo_id", id, "error", closeErr)
		}
		err = terr.New(terr.CodeStoreUnavailable, "webtile-track backend is closed")
	}
	call.err = err
	close(call.done)
	if err != nil {
		return nil, err
	}
	p.tick++
	e := &pooledStore{id: id, st: st, refs: 1, lastUse: p.tick}
	p.entries[id] = e
	p.evictLocked()
	return e, nil
}

// evictLocked evicts least recently used stores until at most max remain pooled. The caller holds p.mu.
func (p *storePool) evictLocked() {
	for len(p.entries) > p.max {
		p.evictLeastRecentLocked()
	}
}

// evictLeastRecentLocked removes the least recently used store from the pool. An idle store closes at once.
// A leased store moves to draining and closes when its last reference is released. The caller holds p.mu.
func (p *storePool) evictLeastRecentLocked() {
	var victim *pooledStore
	for _, e := range p.entries {
		if victim == nil || e.lastUse < victim.lastUse {
			victim = e
		}
	}
	if victim == nil {
		return
	}
	delete(p.entries, victim.id)
	victim.doomed = true
	if victim.refs == 0 {
		p.closeEntryLocked(victim)
		return
	}
	p.draining[victim.id] = victim
}

// closeEntryLocked closes e's store and logs a failure, because an eviction has no caller to return the
// error to. The caller holds p.mu.
func (p *storePool) closeEntryLocked(e *pooledStore) {
	if err := e.st.Close(); err != nil {
		p.logger.Warn("close repository store", "repo_id", e.id, "error", err)
	}
}

// release drops one reference to e. A store that was evicted or closed while it was leased closes on its
// last release.
func (p *storePool) release(e *pooledStore) {
	p.mu.Lock()
	defer p.mu.Unlock()
	e.refs--
	if e.doomed && e.refs == 0 {
		if p.draining[e.id] == e {
			delete(p.draining, e.id)
		}
		p.closeEntryLocked(e)
	}
}

// close closes every idle store, marks every leased store to close on release, and forbids new leases.
// It returns the joined close errors of the stores it closed itself.
func (p *storePool) close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	p.closed = true
	var errs []error
	for id, e := range p.entries {
		delete(p.entries, id)
		e.doomed = true
		if e.refs == 0 {
			errs = append(errs, e.st.Close())
		}
	}
	for _, e := range p.draining {
		e.doomed = true
	}
	return errors.Join(errs...)
}
