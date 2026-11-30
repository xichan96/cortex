// Package store provides a small, dependency-free in-memory implementation of
// memory.Provider. It exists so recall behaviour can be exercised in tests and
// examples without a database; it is not a production store.
package store

import (
	"context"
	"strings"
	"sync"

	"github.com/xichan96/cortex/agent/memory"
)

// Store is an in-memory memory.Provider. It is safe for concurrent use.
type Store struct {
	mu           sync.RWMutex
	users        map[string][]memory.Item
	team         []memory.Item
	instructions map[string]string
}

var _ memory.Provider = (*Store)(nil)

// New returns an empty Store.
func New() *Store {
	return &Store{
		users:        make(map[string][]memory.Item),
		instructions: make(map[string]string),
	}
}

// Add appends one item to a user's memory. Items keep insertion order.
func (s *Store) Add(userID string, item memory.Item) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.users[userID] = append(s.users[userID], cloneItem(item))
}

// AddTeam appends items to the shared team memory.
func (s *Store) AddTeam(items ...memory.Item) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, item := range items {
		s.team = append(s.team, cloneItem(item))
	}
}

// SetInstructions stores a user's standing instructions; an empty string
// clears them.
func (s *Store) SetInstructions(userID, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if text == "" {
		delete(s.instructions, userID)
		return
	}
	s.instructions[userID] = text
}

// Search mirrors the host stores' case-insensitive substring semantics:
// the query matches Value, Key, or any Tag. An empty query lists everything
// for the user, matching memkit's Search behaviour.
func (s *Store) Search(_ context.Context, userID, query string, limit int) ([]memory.Item, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return searchItems(s.users[userID], query, limit), nil
}

// List returns a user's items without filtering.
func (s *Store) List(_ context.Context, userID string, limit int) ([]memory.Item, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return copyLimited(s.users[userID], limit), nil
}

// TeamRecall searches team-shared items.
func (s *Store) TeamRecall(_ context.Context, query string, limit int) ([]memory.Item, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return searchItems(s.team, query, limit), nil
}

// Instructions returns the stored instructions for userID ("" when unset).
func (s *Store) Instructions(_ context.Context, userID string) (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.instructions[userID], nil
}

func searchItems(items []memory.Item, query string, limit int) []memory.Item {
	query = strings.ToLower(strings.TrimSpace(query))
	if query == "" {
		return copyLimited(items, limit)
	}
	hits := make([]memory.Item, 0, len(items))
	for _, item := range items {
		if itemMatches(item, query) {
			hits = append(hits, cloneItem(item))
			if limit > 0 && len(hits) >= limit {
				break
			}
		}
	}
	return hits
}

func itemMatches(item memory.Item, loweredQuery string) bool {
	if strings.Contains(strings.ToLower(item.Value), loweredQuery) ||
		strings.Contains(strings.ToLower(item.Key), loweredQuery) {
		return true
	}
	for _, tag := range item.Tags {
		if strings.Contains(strings.ToLower(tag), loweredQuery) {
			return true
		}
	}
	return false
}

func copyLimited(items []memory.Item, limit int) []memory.Item {
	if len(items) == 0 {
		return nil
	}
	n := len(items)
	if limit > 0 && limit < n {
		n = limit
	}
	out := make([]memory.Item, 0, n)
	for _, item := range items[:n] {
		out = append(out, cloneItem(item))
	}
	return out
}

func cloneItem(item memory.Item) memory.Item {
	if item.Tags != nil {
		item.Tags = append([]string(nil), item.Tags...)
	}
	return item
}
