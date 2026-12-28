package filemeta

import (
	"context"
	"fmt"
	"sync"
	"time"

	share "github.com/averios-gmbh/magma/internal/share"
	houseperm "github.com/averios-gmbh/magma/pkg/perm"
)

// MemoryStore keeps the records in the process. It is what the tests run on
// and the reference implementation of the semantics; a service without a
// configured database runs without any store at all — owner-only workspaces,
// no sharing — rather than on an in-memory one that would forget its grants
// with the process.
type MemoryStore struct {
	mu      sync.Mutex
	records map[string]map[string]*record // owner -> path -> record
}

// record is one path as the store knows it: the disk facts plus the access
// metadata — the owner, the fixed tenant, and the access entries.
type record struct {
	entry     Entry
	updated   time.Time
	updatedBy string
	metadata  *metaDoc
}

// NewMemoryStore returns an empty store.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{records: make(map[string]map[string]*record)}
}

var _ Store = (*MemoryStore)(nil)

// modTrunc normalises a mod time the way the database stores it: UTC,
// milliseconds. Disk times carry more precision than BSON does, and comparing
// untruncated values would call every record changed on every sync.
func modTrunc(t time.Time) time.Time {
	if t.IsZero() {
		return time.Now().UTC().Truncate(time.Millisecond)
	}
	return t.UTC().Truncate(time.Millisecond)
}

func (s *MemoryStore) ownerLocked(owner string) map[string]*record {
	m, ok := s.records[owner]
	if !ok {
		m = make(map[string]*record)
		s.records[owner] = m
	}
	return m
}

func newRecord(owner string, e Entry, now time.Time, actor string) *record {
	return &record{
		entry:     Entry{Path: e.Path, Kind: e.Kind, Size: e.Size, Mod: modTrunc(e.Mod)},
		updated:   now,
		updatedBy: actor,
		metadata:  defaultMetadata(owner),
	}
}

// Sync implements Store.Sync.
func (s *MemoryStore) Sync(_ context.Context, userID string, entries []Entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC().Truncate(time.Millisecond)
	owner := s.ownerLocked(userID)
	listed := make(map[string]bool, len(entries))
	for _, e := range entries {
		listed[e.Path] = true
		mod := modTrunc(e.Mod)
		old, ok := owner[e.Path]
		if ok && old.entry.Kind == e.Kind && old.entry.Size == e.Size && old.entry.Mod.Equal(mod) {
			// Unchanged on disk: keep the record, and with it the
			// updated-by trail and the access entries.
			continue
		}
		rec := newRecord(userID, Entry{Path: e.Path, Kind: e.Kind, Size: e.Size, Mod: mod}, now, userID)
		if old != nil {
			// A changed file keeps its access entries; the record is new.
			rec.metadata = old.metadata
		}
		owner[e.Path] = rec
	}
	// Everything the owner held that the disk no longer lists is gone,
	// access entries and all.
	for path := range owner {
		if !listed[path] {
			delete(owner, path)
		}
	}
	return nil
}

// Touch implements Store.Touch.
func (s *MemoryStore) Touch(_ context.Context, owner, actor string, entries []Entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC().Truncate(time.Millisecond)
	recs := s.ownerLocked(owner)
	for _, e := range entries {
		if old, ok := recs[e.Path]; ok {
			old.entry = Entry{Path: e.Path, Kind: e.Kind, Size: e.Size, Mod: modTrunc(e.Mod)}
			old.updated = now
			old.updatedBy = actor
		} else {
			recs[e.Path] = newRecord(owner, e, now, actor)
		}
		// The ancestor directories of the written path join the store when
		// they have no record yet, so the access check can walk up to a
		// grant on a folder that was created around this write.
		for _, a := range Ancestors(e.Path) {
			if _, ok := recs[a]; !ok {
				recs[a] = newRecord(owner, Entry{Path: a, Kind: KindDir, Mod: now}, now, actor)
			}
		}
	}
	return nil
}

// Ensure implements Store.Ensure.
func (s *MemoryStore) Ensure(_ context.Context, owner string, e Entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	recs := s.ownerLocked(owner)
	if _, ok := recs[e.Path]; ok {
		return nil // the record rides on as it is
	}
	recs[e.Path] = newRecord(owner, e, time.Now().UTC().Truncate(time.Millisecond), "")
	return nil
}

// CanAccess implements Store.CanAccess. The entries on the path and on its
// ancestor directories are collected, and the house filter semantics run on
// them: an entry honours the actor when it matches (O with the user id, G
// with a group id, X with the public id) and its code carries one of the
// needed bits.
func (s *MemoryStore) CanAccess(_ context.Context, actor share.Claims, owner, path, perm string) (bool, error) {
	if actor.GetUserId() == owner {
		return true, nil
	}
	bits, err := PermBits(perm)
	if err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	recs := s.records[owner]
	if recs == nil {
		return false, nil
	}
	for _, p := range append([]string{path}, Ancestors(path)...) {
		rec, ok := recs[p]
		if !ok || rec.metadata == nil {
			continue
		}
		for _, a := range rec.metadata.Access {
			if EntryMatches(a, actor) && houseperm.ToPermValue(a.Type, nil)&bits > 0 {
				return true, nil
			}
		}
	}
	return false, nil
}

// Grants implements Store.Grants.
func (s *MemoryStore) Grants(_ context.Context, owner, path string) ([]share.Access, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.records[owner][path]
	if !ok || rec.metadata == nil {
		return []share.Access{}, nil
	}
	out := make([]share.Access, len(rec.metadata.Access))
	copy(out, rec.metadata.Access)
	return out, nil
}

// Grant implements Store.Grant.
func (s *MemoryStore) Grant(_ context.Context, owner, path string, access ...share.Access) error {
	entries := make([]share.Access, 0, len(access))
	for _, a := range access {
		a, err := NormalizeAccess(a)
		if err != nil {
			return err
		}
		entries = append(entries, a)
	}
	if len(entries) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.records[owner][path]
	if !ok {
		return fmt.Errorf("%w: %s/%s", errNoRecord, owner, path)
	}
	if rec.metadata == nil {
		rec.metadata = defaultMetadata(owner)
	}
	for _, a := range entries {
		found := false
		for i := range rec.metadata.Access {
			if rec.metadata.Access[i].Type == a.Type && rec.metadata.Access[i].Id == a.Id {
				rec.metadata.Access[i] = a
				found = true
				break
			}
		}
		if !found {
			rec.metadata.Access = append(rec.metadata.Access, a)
		}
	}
	return nil
}

// Revoke implements Store.Revoke.
func (s *MemoryStore) Revoke(_ context.Context, owner, path string, access share.Access) (bool, error) {
	access, err := NormalizeAccess(access)
	if err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.records[owner][path]
	if !ok || rec.metadata == nil {
		return false, nil
	}
	out := rec.metadata.Access[:0:0]
	existed := false
	for _, a := range rec.metadata.Access {
		if a.Type == access.Type && a.Id == access.Id {
			existed = true
			continue
		}
		out = append(out, a)
	}
	if !existed {
		return false, nil
	}
	rec.metadata.Access = out
	return true, nil
}

// SharedWith implements Store.SharedWith: every record of every owner but
// the actor holds an access entry the actor matches — on the record itself
// or on one of its ancestor directories.
func (s *MemoryStore) SharedWith(_ context.Context, actor share.Claims) ([]SharedEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []SharedEntry
	for owner, recs := range s.records {
		if owner == actor.GetUserId() {
			continue // the owner's entries are the owner's, not a share
		}
		// The matching entries of every record, keyed by path, including
		// the ones inherited from the ancestor directories.
		permsByPath := make(map[string]string, len(recs))
		for path := range recs {
			chain := append([]string{path}, Ancestors(path)...)
			entries := make([]share.Access, 0, len(chain))
			for _, p := range chain {
				if r, ok := recs[p]; ok && r.metadata != nil {
					for _, a := range r.metadata.Access {
						if EntryMatches(a, actor) {
							entries = append(entries, a)
						}
					}
				}
			}
			if perms := StrongestPerms(entries, actor); perms != "" {
				permsByPath[path] = perms
			}
		}
		for path, perms := range permsByPath {
			rec := recs[path]
			out = append(out, SharedEntry{
				Owner:   owner,
				Path:    rec.entry.Path,
				Kind:    rec.entry.Kind,
				Perms:   perms,
				Size:    rec.entry.Size,
				Updated: rec.updated,
			})
		}
	}
	sortShared(out)
	return out, nil
}
