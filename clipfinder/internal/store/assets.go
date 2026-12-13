// Package store holds the pipeline's AssetStore, its per-request JSON files,
// the results.json builder and the janitors (PIPELINE.md 4.7, 4.10, 11).
package store

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"sync"

	clipcut "github.com/shtmthw/Iris"
	"github.com/shtmthw/clipfinder/internal/atomicfile"
	"github.com/shtmthw/clipfinder/internal/request"
)

// AssetStore is clipcut's AssetStore: an in-memory map persisted per request
// to DataRoot/requests/<id>/assets.json, which holds absolute paths and is
// never served.
type AssetStore struct {
	mu       sync.RWMutex
	dataRoot string
	assets   map[string]clipcut.Asset
}

// NewAssetStore returns an empty store under dataRoot.
func NewAssetStore(dataRoot string) *AssetStore {
	return &AssetStore{dataRoot: dataRoot, assets: map[string]clipcut.Asset{}}
}

// Get implements clipcut.AssetStore.
func (s *AssetStore) Get(_ context.Context, id string) (clipcut.Asset, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	a, ok := s.assets[id]
	if !ok {
		return clipcut.Asset{}, clipcut.ErrNotFound
	}
	return a, nil
}

// Put registers an asset and persists its request's assets.json.
func (s *AssetStore) Put(a clipcut.Asset) error {
	if !request.ValidID(a.ID) || !request.ValidID(a.RequestID) {
		return fmt.Errorf("store: invalid ids %q/%q", a.ID, a.RequestID)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.assets[a.ID] = a
	return s.persist(a.RequestID)
}

// Delete removes an asset and persists.
func (s *AssetStore) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.assets[id]
	if !ok {
		return nil
	}
	delete(s.assets, id)
	return s.persist(a.RequestID)
}

// DropRequest forgets every asset of a request (its files are deleted elsewhere).
func (s *AssetStore) DropRequest(requestID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, a := range s.assets {
		if a.RequestID == requestID {
			delete(s.assets, id)
		}
	}
}

// persist writes the request's assets; the caller holds mu.
func (s *AssetStore) persist(requestID string) error {
	list := []clipcut.Asset{}
	for _, a := range s.assets {
		if a.RequestID == requestID {
			list = append(list, a)
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	return atomicfile.WriteJSON(filepath.Join(s.dataRoot, "requests", requestID, "assets.json"), list)
}
