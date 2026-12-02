package driver

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	defaultMaxTabSessions = 32
	defaultTabIdleTTL     = 30 * time.Minute
)

type tabConnEntry struct {
	mu       sync.Mutex
	conn     *sql.Conn
	db       string
	inTx     bool
	lastUsed time.Time
}

// TabSessionManager pins one *sql.Conn per console tabID so session-scoped state
// (temporary tables, SET/ALTER SESSION variables, and transactions) persists across runs.
type TabSessionManager struct {
	mu       sync.Mutex
	sessions map[string]*tabConnEntry
	poolFor  func(database string) (*sql.DB, error)
	cleanup  func(ctx context.Context, conn *sql.Conn)
}

// NewTabSessionManager creates a TabSessionManager backed by the given pool resolver.
func NewTabSessionManager(poolFor func(database string) (*sql.DB, error)) *TabSessionManager {
	return &TabSessionManager{
		sessions: make(map[string]*tabConnEntry),
		poolFor:  poolFor,
	}
}

// SetCleanup registers an optional hook called before a pinned *sql.Conn is returned to the pool.
func (m *TabSessionManager) SetCleanup(fn func(ctx context.Context, conn *sql.Conn)) {
	m.mu.Lock()
	m.cleanup = fn
	m.mu.Unlock()
}

func (m *TabSessionManager) closeConn(conn *sql.Conn) {
	if conn == nil {
		return
	}
	m.mu.Lock()
	cleanup := m.cleanup
	m.mu.Unlock()
	if cleanup != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		cleanup(ctx, conn)
		cancel()
	}
	_ = conn.Close()
}

func (m *TabSessionManager) getOrCreateEntry(tabID string) *tabConnEntry {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sessions == nil {
		m.sessions = make(map[string]*tabConnEntry)
	}
	if e, ok := m.sessions[tabID]; ok {
		return e
	}
	now := time.Now()
	// Evict idle sessions without active transactions if we exceed TTL or capacity.
	var stale []*sql.Conn
	for id, entry := range m.sessions {
		if entry.mu.TryLock() {
			if !entry.inTx && entry.conn != nil && now.Sub(entry.lastUsed) > defaultTabIdleTTL {
				stale = append(stale, entry.conn)
				entry.conn = nil
				delete(m.sessions, id)
			}
			entry.mu.Unlock()
		}
	}
	if len(m.sessions) >= defaultMaxTabSessions {
		var oldestID string
		var oldestEntry *tabConnEntry
		var oldestTime time.Time
		for id, entry := range m.sessions {
			if entry.mu.TryLock() {
				isCandidate := !entry.inTx && (oldestEntry == nil || entry.lastUsed.Before(oldestTime))
				if isCandidate {
					oldestID = id
					oldestEntry = entry
					oldestTime = entry.lastUsed
				}
				entry.mu.Unlock()
			}
		}
		if oldestEntry != nil && oldestEntry.mu.TryLock() {
			if !oldestEntry.inTx {
				if oldestEntry.conn != nil {
					stale = append(stale, oldestEntry.conn)
					oldestEntry.conn = nil
				}
				delete(m.sessions, oldestID)
			}
			oldestEntry.mu.Unlock()
		}
	}
	if len(stale) > 0 {
		go func(conns []*sql.Conn) {
			for _, c := range conns {
				m.closeConn(c)
			}
		}(stale)
	}
	e := &tabConnEntry{lastUsed: now}
	m.sessions[tabID] = e
	return e
}

// Acquire returns a pinned *sql.Conn for tabID and database along with a release callback.
// sessionReset is true when a previous broken connection had to be replaced.
func (m *TabSessionManager) Acquire(ctx context.Context, tabID, database string) (conn *sql.Conn, release func(), sessionReset bool, err error) {
	e := m.getOrCreateEntry(tabID)
	e.mu.Lock()

	if e.conn != nil {
		if !e.inTx && database != "" && e.db != "" && e.db != database {
			m.closeConn(e.conn)
			e.conn = nil
		} else if pErr := e.conn.PingContext(ctx); pErr != nil {
			_ = e.conn.Close()
			e.conn = nil
			sessionReset = true
		}
	}

	if e.conn == nil {
		pool, pErr := m.poolFor(database)
		if pErr != nil {
			e.mu.Unlock()
			return nil, nil, sessionReset, pErr
		}
		c, cErr := pool.Conn(ctx)
		if cErr != nil {
			e.mu.Unlock()
			return nil, nil, sessionReset, cErr
		}
		e.conn = c
		e.db = database
		e.inTx = false
	}
	e.lastUsed = time.Now()

	return e.conn, func() { e.mu.Unlock() }, sessionReset, nil
}

// BeginTxForTab opens a transaction on the tab's pinned session.
func (m *TabSessionManager) BeginTxForTab(ctx context.Context, tabID, database string) (*sql.Tx, error) {
	conn, release, _, err := m.Acquire(ctx, tabID, database)
	if err != nil {
		return nil, err
	}
	defer release()

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	e := m.getOrCreateEntry(tabID)
	e.inTx = true
	return tx, nil
}

// TxEnded marks the tab's active transaction as finished.
func (m *TabSessionManager) TxEnded(tabID string) {
	m.mu.Lock()
	e, ok := m.sessions[tabID]
	m.mu.Unlock()
	if !ok {
		return
	}
	e.mu.Lock()
	e.inTx = false
	e.lastUsed = time.Now()
	e.mu.Unlock()
}

// WithRawConn invokes fn with the underlying driver connection for an active tab session.
func (m *TabSessionManager) WithRawConn(tabID string, fn func(driverConn any) error) error {
	m.mu.Lock()
	e, ok := m.sessions[tabID]
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("no active session for tab %q", tabID)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.conn == nil {
		return fmt.Errorf("tab %q has no open connection", tabID)
	}
	return e.conn.Raw(fn)
}

// CloseSession closes and removes any pinned connection for tabID.
func (m *TabSessionManager) CloseSession(tabID string) {
	m.mu.Lock()
	e, ok := m.sessions[tabID]
	if ok {
		delete(m.sessions, tabID)
	}
	m.mu.Unlock()
	if !ok {
		return
	}
	e.mu.Lock()
	if e.conn != nil {
		m.closeConn(e.conn)
		e.conn = nil
	}
	e.inTx = false
	e.mu.Unlock()
}

// CloseSessionsForDatabase closes all pinned tab connections targeting database (e.g. before DROP DATABASE).
func (m *TabSessionManager) CloseSessionsForDatabase(database string) {
	database = strings.TrimSpace(database)
	if database == "" {
		return
	}
	m.mu.Lock()
	var matched []*tabConnEntry
	for k, e := range m.sessions {
		if strings.EqualFold(e.db, database) {
			matched = append(matched, e)
			delete(m.sessions, k)
		}
	}
	m.mu.Unlock()
	for _, e := range matched {
		e.mu.Lock()
		if e.conn != nil {
			m.closeConn(e.conn)
			e.conn = nil
		}
		e.inTx = false
		e.mu.Unlock()
	}
}

// CloseAll closes all pinned tab connections.
func (m *TabSessionManager) CloseAll() {
	m.mu.Lock()
	entries := make([]*tabConnEntry, 0, len(m.sessions))
	for k, e := range m.sessions {
		entries = append(entries, e)
		delete(m.sessions, k)
	}
	m.mu.Unlock()
	for _, e := range entries {
		e.mu.Lock()
		if e.conn != nil {
			m.closeConn(e.conn)
			e.conn = nil
		}
		e.inTx = false
		e.mu.Unlock()
	}
}
