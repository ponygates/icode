package repository

import (
	"errors"
	"sync"
)

type Item struct {
	ID   string
	Name string
}

type Store struct {
	mu    sync.RWMutex
	items map[string]Item
}

func NewStore() *Store { return &Store{items: make(map[string]Item)} }
func (s *Store) Add(item Item) error {
	if item.ID == "" {
		return errors.New("empty id")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.items[item.ID] = item
	return nil
}
func (s *Store) Get(id string) (Item, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	item, ok := s.items[id]
	if !ok {
		return Item{}, errors.New("not found")
	}
	return item, nil
}
func (s *Store) All() []Item {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Item, 0, len(s.items))
	for _, item := range s.items {
		out = append(out, item)
	}
	return out
}
