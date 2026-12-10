// Package engine implements the Webtile Track backend. This file keeps the bounded pool of open
// per-repository stores with reference counts, so that a store evicted while an operation still uses
// it closes only after that operation releases it.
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

// storePool keeps at most max repository stores open and evicts the least recently used one first.
// It is safe for concurrent use.
type storePool struct {
	mu      sync.Mutex
	max     int
	tick    uint64
	entries map[string]*pooledStore
	closed  bool
	logger  *slog.Logger
}

// newStorePool returns an empty pool that keeps at most max stores open.
func newStorePool(maxOpen int, logger *slog.Logger) *storePool {
	return &storePool{max: maxOpen, entries: make(map[string]*pooledStore), logger: logger}
}

// acquire returns the pooled store for id with one reference taken. A store that is not pooled is opened
// with open while the pool lock is held, so one repository is never opened twice.
func (p *storePool) acquire(id string, open func() (*store.SQLiteStore, error)) (*pooledStore, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, terr.New(terr.CodeStoreUnavailable, "webtile-track backend is closed")
	}
	p.tick++
	if e, ok := p.entries[id]; ok {
		e.refs++
		e.lastUse = p.tick
		return e, nil
	}
	st, err := open()
	if err != nil {
		return nil, err
	}
	e := &pooledStore{id: id, st: st, refs: 1, lastUse: p.tick}
	p.entries[id] = e
	for len(p.entries) > p.max {
		p.evictLeastRecentLocked()
	}
	return e, nil
}

// evictLeastRecentLocked removes the least recently used store from the pool. An idle store closes at once;
// a leased store closes when its last reference is released. The caller holds p.mu.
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
	}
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
	return errors.Join(errs...)
}
