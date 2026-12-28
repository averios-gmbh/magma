package filemeta

import (
	"context"
	"errors"
	"testing"
	"time"

	share "github.com/averios-gmbh/magma/internal/share"
)

func TestAncestors(t *testing.T) {
	got := Ancestors("a/b/c.txt")
	want := []string{"a/b", "a"}
	if len(got) != len(want) {
		t.Fatalf("Ancestors = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("Ancestors[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	if got := Ancestors("top.txt"); len(got) != 0 {
		t.Errorf("Ancestors of a top-level path = %v, want none", got)
	}
}

func TestCodesAndLadder(t *testing.T) {
	// The nine codes: the O tier for the user, the G tier for the group,
	// the X tier for public.
	cases := []struct{ tier, perms, code string }{
		{TierUser, PermsRead, "OR"}, {TierUser, PermsWrite, "OW"}, {TierUser, PermsDelete, "OD"},
		{TierGroup, PermsRead, "GR"}, {TierGroup, PermsWrite, "GW"}, {TierGroup, PermsDelete, "GD"},
		{TierPublic, PermsRead, "XR"}, {TierPublic, PermsWrite, "XW"}, {TierPublic, PermsDelete, "XD"},
	}
	for _, tc := range cases {
		got, err := Codes(tc.tier, tc.perms)
		if err != nil || got != tc.code {
			t.Errorf("Codes(%q, %q) = %q, %v; want %q", tc.tier, tc.perms, got, err, tc.code)
		}
	}

	// The ladder stacks: read alone, write carries read, delete carries
	// both.
	read, _ := GrantEntries(TierUser, "bob", PermsRead)
	if len(read) != 1 || read[0] != (share.Access{Type: "OR", Id: "bob"}) {
		t.Errorf("read entries = %+v, want one OR on bob", read)
	}
	write, _ := GrantEntries(TierUser, "bob", PermsWrite)
	if len(write) != 2 || write[0].Type != "OR" || write[1].Type != "OW" {
		t.Errorf("write entries = %+v, want OR and OW on bob", write)
	}
	del, _ := GrantEntries(TierGroup, "team", PermsDelete)
	if len(del) != 3 || del[0].Type != "GR" || del[1].Type != "GW" || del[2].Type != "GD" {
		t.Errorf("delete entries = %+v, want GR GW GD on team", del)
	}
	pub, _ := GrantEntries(TierPublic, "", PermsRead)
	if len(pub) != 1 || pub[0] != (share.Access{Type: "XR", Id: PublicID}) {
		t.Errorf("public entries = %+v, want one XR on *", pub)
	}

	// The guards: a bad tier, a bad permission, a user or group grant
	// without an id.
	if _, err := GrantEntries("admin", "bob", PermsRead); !errors.Is(err, ErrBadTier) {
		t.Errorf("bad tier error = %v, want ErrBadTier", err)
	}
	if _, err := GrantEntries(TierUser, "bob", "admin"); !errors.Is(err, ErrBadPerms) {
		t.Errorf("bad perms error = %v, want ErrBadPerms", err)
	}
	if _, err := GrantEntries(TierUser, " ", PermsRead); !errors.Is(err, ErrBadTier) {
		t.Errorf("empty user id error = %v, want ErrBadTier", err)
	}
}

func TestNormalizePermsAndAccess(t *testing.T) {
	if p, err := NormalizePerms(" read "); err != nil || p != PermsRead {
		t.Errorf("NormalizePerms(%q) = %q, %v", " read ", p, err)
	}
	if p, err := NormalizePerms(PermsDelete); err != nil || p != PermsDelete {
		t.Errorf("NormalizePerms(delete) = %q, %v", p, err)
	}
	if _, err := NormalizePerms("admin"); !errors.Is(err, ErrBadPerms) {
		t.Errorf("NormalizePerms(admin) error = %v, want ErrBadPerms", err)
	}

	if a, err := NormalizeAccess(share.Access{Type: " or ", Id: " bob "}); err != nil ||
		a != (share.Access{Type: "OR", Id: "bob"}) {
		t.Errorf("NormalizeAccess = %+v, %v; want OR on bob", a, err)
	}
	if _, err := NormalizeAccess(share.Access{Type: "XX", Id: "bob"}); !errors.Is(err, ErrBadAccess) {
		t.Errorf("unknown code error = %v, want ErrBadAccess", err)
	}
	if _, err := NormalizeAccess(share.Access{Type: "OR", Id: " "}); !errors.Is(err, ErrBadAccess) {
		t.Errorf("empty id error = %v, want ErrBadAccess", err)
	}
}

func TestEntryMatches(t *testing.T) {
	user := NewActorClaims("bob")
	grouped := NewActorClaims("carol").WithGroups([]string{"team", "ops"})

	// An O entry honours the user it names, a G entry the groups the
	// actor carries, an X entry the public.
	if !EntryMatches(share.Access{Type: "OR", Id: "bob"}, user) {
		t.Error("the O entry naming the actor should match")
	}
	if EntryMatches(share.Access{Type: "OR", Id: "alice"}, user) {
		t.Error("an O entry naming another user should not match")
	}
	if !EntryMatches(share.Access{Type: "GW", Id: "team"}, grouped) {
		t.Error("a G entry naming one of the actor's groups should match")
	}
	if EntryMatches(share.Access{Type: "GW", Id: "dev"}, grouped) {
		t.Error("a G entry naming a foreign group should not match")
	}
	if !EntryMatches(share.Access{Type: "XR", Id: PublicID}, user) {
		t.Error("an X entry on the public id should match every actor")
	}
	if EntryMatches(share.Access{Type: "XR", Id: "bob"}, user) {
		t.Error("an X entry naming a user should not match — only the public id does")
	}
}

func TestStrongestPerms(t *testing.T) {
	user := NewActorClaims("bob")
	entries := []share.Access{
		{Type: "OR", Id: "bob"},
		{Type: "OW", Id: "bob"},
	}
	if got := StrongestPerms(entries, user); got != PermsWrite {
		t.Errorf("StrongestPerms = %q, want write", got)
	}
	entries = append(entries, share.Access{Type: "OD", Id: "bob"})
	if got := StrongestPerms(entries, user); got != PermsDelete {
		t.Errorf("StrongestPerms = %q, want delete", got)
	}
	if got := StrongestPerms([]share.Access{{Type: "OR", Id: "alice"}}, user); got != "" {
		t.Errorf("StrongestPerms of a foreign entry = %q, want empty", got)
	}
	if got := StrongestPerms(nil, user); got != "" {
		t.Errorf("StrongestPerms(nil) = %q, want empty", got)
	}
}

// seedSync records a small workspace tree: the file, its folder and a second
// file at the top.
func seedSync(t *testing.T, s *MemoryStore, user string) {
	t.Helper()
	mod := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	err := s.Sync(context.Background(), user, []Entry{
		{Path: "notes.txt", Kind: KindFile, Size: 12, Mod: mod},
		{Path: "docs", Kind: KindDir, Mod: mod},
		{Path: "docs/plan.md", Kind: KindFile, Size: 34, Mod: mod},
	})
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
}

// grant is the test's share call: the ladder entries of a tier × perms
// grant on a path.
func grant(t *testing.T, s *MemoryStore, owner, path, tier, id, perms string) {
	t.Helper()
	entries, err := GrantEntries(tier, id, perms)
	if err != nil {
		t.Fatalf("GrantEntries: %v", err)
	}
	if err := s.Grant(context.Background(), owner, path, entries...); err != nil {
		t.Fatalf("Grant: %v", err)
	}
}

func TestDefaultAccessOnInsert(t *testing.T) {
	ctx := context.Background()
	s := NewMemoryStore()
	seedSync(t, s, "alice")

	// A new record carries the owner's default access: OR, OW and OD with
	// the owner's id.
	entries, err := s.Grants(ctx, "alice", "notes.txt")
	if err != nil {
		t.Fatalf("Grants: %v", err)
	}
	want := DefaultAccess("alice")
	if len(entries) != len(want) {
		t.Fatalf("default access = %+v, want %+v", entries, want)
	}
	for i := range want {
		if entries[i] != want[i] {
			t.Errorf("default access[%d] = %+v, want %+v", i, entries[i], want[i])
		}
	}
}

func TestSyncRecordsAndSweeps(t *testing.T) {
	ctx := context.Background()
	s := NewMemoryStore()
	seedSync(t, s, "alice")

	// An entry on the file survives an unchanged re-sync...
	grant(t, s, "alice", "notes.txt", TierUser, "bob", PermsRead)
	if err := s.Sync(ctx, "alice", []Entry{
		{Path: "notes.txt", Kind: KindFile, Size: 12, Mod: time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)},
		{Path: "docs", Kind: KindDir},
		{Path: "docs/plan.md", Kind: KindFile, Size: 34},
	}); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	entries, err := s.Grants(ctx, "alice", "notes.txt")
	if err != nil {
		t.Fatalf("Grants: %v", err)
	}
	if len(entries) != 4 { // the owner trio plus the one entry
		t.Errorf("an unchanged re-sync lost the entry: %+v", entries)
	}
	found := false
	for _, a := range entries {
		if a.Type == "OR" && a.Id == "bob" {
			found = true
		}
	}
	if !found {
		t.Errorf("the entry on bob is gone: %+v", entries)
	}

	// ...and a changed file keeps its entries too.
	if err := s.Sync(ctx, "alice", []Entry{
		{Path: "notes.txt", Kind: KindFile, Size: 99, Mod: time.Now()},
		{Path: "docs", Kind: KindDir},
		{Path: "docs/plan.md", Kind: KindFile, Size: 34},
	}); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	entries, _ = s.Grants(ctx, "alice", "notes.txt")
	if len(entries) != 4 {
		t.Errorf("a changed file lost its entries: %+v", entries)
	}

	// A path the disk no longer holds is gone, entries and all.
	if err := s.Sync(ctx, "alice", []Entry{
		{Path: "docs", Kind: KindDir},
		{Path: "docs/plan.md", Kind: KindFile, Size: 34},
	}); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if ok, err := s.CanAccess(ctx, NewActorClaims("bob"), "alice", "notes.txt", PermsRead); err != nil || ok {
		t.Errorf("a swept path still answers CanAccess = %v, %v", ok, err)
	}
	if _, err := s.Grants(ctx, "alice", "notes.txt"); err != nil {
		t.Errorf("Grants on a swept path: %v", err)
	}
}

func TestCanAccessGrantsAndInheritance(t *testing.T) {
	ctx := context.Background()
	s := NewMemoryStore()
	seedSync(t, s, "alice")

	// The owner holds everything without a grant.
	if ok, err := s.CanAccess(ctx, NewActorClaims("alice"), "alice", "docs/plan.md", PermsWrite); err != nil || !ok {
		t.Fatalf("owner CanAccess = %v, %v", ok, err)
	}
	// Nobody else holds anything by default.
	if ok, err := s.CanAccess(ctx, NewActorClaims("bob"), "alice", "notes.txt", PermsRead); err != nil || ok {
		t.Fatalf("stranger CanAccess = %v, %v", ok, err)
	}

	// A grant on the file covers the file only.
	grant(t, s, "alice", "notes.txt", TierUser, "bob", PermsRead)
	if ok, _ := s.CanAccess(ctx, NewActorClaims("bob"), "alice", "notes.txt", PermsRead); !ok {
		t.Error("the grantee should read the granted file")
	}
	if ok, _ := s.CanAccess(ctx, NewActorClaims("bob"), "alice", "notes.txt", PermsWrite); ok {
		t.Error("read should not cover write")
	}
	if ok, _ := s.CanAccess(ctx, NewActorClaims("bob"), "alice", "notes.txt", PermsDelete); ok {
		t.Error("read should not cover delete")
	}
	if ok, _ := s.CanAccess(ctx, NewActorClaims("bob"), "alice", "docs/plan.md", PermsRead); ok {
		t.Error("a file grant should not leak into the sibling")
	}

	// A grant on a folder covers everything below, present and future.
	grant(t, s, "alice", "docs", TierUser, "carol", PermsWrite)
	if ok, _ := s.CanAccess(ctx, NewActorClaims("carol"), "alice", "docs/plan.md", PermsRead); !ok {
		t.Error("a folder grant should cover the file below (write carries read)")
	}
	if err := s.Touch(ctx, "alice", "alice", []Entry{
		{Path: "docs/new.txt", Kind: KindFile, Size: 1},
	}); err != nil {
		t.Fatalf("Touch: %v", err)
	}
	if ok, _ := s.CanAccess(ctx, NewActorClaims("carol"), "alice", "docs/new.txt", PermsWrite); !ok {
		t.Error("a folder grant should cover a file created after it")
	}
	if ok, _ := s.CanAccess(ctx, NewActorClaims("carol"), "alice", "docs/new.txt", PermsDelete); ok {
		t.Error("write should not cover delete")
	}

	// The union of a coarse and a fine grant: write on the folder, read on
	// the file — the file is writable through the folder grant.
	if ok, _ := s.CanAccess(ctx, NewActorClaims("carol"), "alice", "docs/plan.md", PermsWrite); !ok {
		t.Error("the folder grant should cover write on the file below")
	}
}

func TestGroupAndPublicEntries(t *testing.T) {
	ctx := context.Background()
	s := NewMemoryStore()
	seedSync(t, s, "alice")

	// A group grant honours every member of the group...
	grant(t, s, "alice", "notes.txt", TierGroup, "team", PermsRead)
	if ok, _ := s.CanAccess(ctx, NewActorClaims("bob").WithGroups([]string{"team"}), "alice", "notes.txt", PermsRead); !ok {
		t.Error("a group member should read the group grant")
	}
	// ...and no one outside it.
	if ok, _ := s.CanAccess(ctx, NewActorClaims("bob").WithGroups([]string{"dev"}), "alice", "notes.txt", PermsRead); ok {
		t.Error("a non-member should not read the group grant")
	}

	// A public grant on the folder honours every actor below it...
	grant(t, s, "alice", "docs", TierPublic, "", PermsRead)
	if ok, _ := s.CanAccess(ctx, NewActorClaims("dave"), "alice", "docs/plan.md", PermsRead); !ok {
		t.Error("a public grant should cover every actor")
	}
	// ...and does not leak to the top.
	if ok, _ := s.CanAccess(ctx, NewActorClaims("dave"), "alice", "notes.txt", PermsRead); ok {
		t.Error("the public grant on the folder should not leak to the top")
	}
}

func TestTouchRecordsAncestorsWithoutSweeping(t *testing.T) {
	ctx := context.Background()
	s := NewMemoryStore()
	seedSync(t, s, "alice")

	// Touch must not remove anything the listing recorded.
	if err := s.Touch(ctx, "alice", "alice", []Entry{
		{Path: "deep/a/b.txt", Kind: KindFile, Size: 3},
	}); err != nil {
		t.Fatalf("Touch: %v", err)
	}
	if ok, err := s.CanAccess(ctx, NewActorClaims("alice"), "alice", "notes.txt", PermsRead); err != nil || !ok {
		t.Errorf("Touch removed a listed path: %v", err)
	}
	// The ancestors of the written path joined the store, so a grant on a
	// folder created around the write resolves for a sibling below.
	grant(t, s, "alice", "deep", TierUser, "bob", PermsRead)
	if ok, _ := s.CanAccess(ctx, NewActorClaims("bob"), "alice", "deep/a/b.txt", PermsRead); !ok {
		t.Error("the ancestor grant should cover the written file")
	}
}

func TestGrantRevokeAndSharedWith(t *testing.T) {
	ctx := context.Background()
	s := NewMemoryStore()
	seedSync(t, s, "alice")

	// A write grant on the folder, then a read grant replacing one of its
	// entries: the entry of the same {type, id} is replaced, the rest ride
	// on.
	grant(t, s, "alice", "docs", TierUser, "bob", PermsWrite)
	if err := s.Grant(ctx, "alice", "docs", share.Access{Type: "OR", Id: "bob"}); err != nil {
		t.Fatalf("Grant again: %v", err)
	}
	entries, _ := s.Grants(ctx, "alice", "docs")
	orCount, owCount := 0, 0
	for _, a := range entries {
		if a.Type == "OR" && a.Id == "bob" {
			orCount++
		}
		if a.Type == "OW" && a.Id == "bob" {
			owCount++
		}
	}
	if orCount != 1 || owCount != 1 {
		t.Errorf("entries = %+v, want one OR and one OW on bob", entries)
	}

	// A grant on a folder lists the folder and everything below it.
	shared, err := s.SharedWith(ctx, NewActorClaims("bob"))
	if err != nil {
		t.Fatalf("SharedWith: %v", err)
	}
	perms := map[string]string{}
	for _, e := range shared {
		perms[e.Path] = e.Perms
	}
	if len(perms) != 2 || perms["docs"] != PermsWrite || perms["docs/plan.md"] != PermsWrite {
		t.Errorf("SharedWith = %+v, want docs and docs/plan.md as write", shared)
	}
	for _, e := range shared {
		if e.Owner != "alice" || e.Kind == "" || e.Updated.IsZero() {
			t.Errorf("SharedEntry incomplete: %+v", e)
		}
	}

	// The grantee sees nothing of their own here; the owner's listing is not
	// polluted by the grant — the owner's default entries are the owner's.
	if shared, _ := s.SharedWith(ctx, NewActorClaims("alice")); len(shared) != 0 {
		t.Errorf("SharedWith(alice) = %+v, want none", shared)
	}

	// Revoking the read entry leaves the write one: the listing still shows
	// the paths, as write — the tiers are honoured on their own codes, the
	// way the house filter runs them.
	ok, err := s.Revoke(ctx, "alice", "docs", share.Access{Type: "OR", Id: "bob"})
	if err != nil || !ok {
		t.Fatalf("Revoke = %v, %v", ok, err)
	}
	if ok, _ := s.Revoke(ctx, "alice", "docs", share.Access{Type: "OR", Id: "bob"}); ok {
		t.Error("revoking twice should report no entry")
	}
	shared, _ = s.SharedWith(ctx, NewActorClaims("bob"))
	if len(shared) != 2 {
		t.Errorf("SharedWith after the read revoke = %+v, want the paths still as write", shared)
	}
	for _, e := range shared {
		if e.Perms != PermsWrite {
			t.Errorf("SharedEntry %s perms = %q, want write", e.Path, e.Perms)
		}
	}
	if ok, _ := s.CanAccess(ctx, NewActorClaims("bob"), "alice", "docs/plan.md", PermsRead); ok {
		t.Error("the read entry is gone — read should no longer answer")
	}
	if ok, _ := s.CanAccess(ctx, NewActorClaims("bob"), "alice", "docs/plan.md", PermsWrite); !ok {
		t.Error("the write entry alone should still cover write")
	}

	// Revoking the last entry empties the listing.
	if ok, err := s.Revoke(ctx, "alice", "docs", share.Access{Type: "OW", Id: "bob"}); err != nil || !ok {
		t.Fatalf("Revoke OW = %v, %v", ok, err)
	}
	if shared, _ := s.SharedWith(ctx, NewActorClaims("bob")); len(shared) != 0 {
		t.Errorf("SharedWith after the full revoke = %+v, want none", shared)
	}
	if ok, _ := s.CanAccess(ctx, NewActorClaims("bob"), "alice", "docs/plan.md", PermsWrite); ok {
		t.Error("the revoked entry still answers")
	}
}

func TestGrantNeedsARecord(t *testing.T) {
	s := NewMemoryStore()
	err := s.Grant(context.Background(), "alice", "ghost.txt", share.Access{Type: "OR", Id: "bob"})
	if err == nil {
		t.Error("Grant on a path without a record should fail")
	}
}

func TestEnsureOnlyFillsGaps(t *testing.T) {
	ctx := context.Background()
	s := NewMemoryStore()
	seedSync(t, s, "alice")

	// An existing record — entries and trail included — rides on as it is.
	grant(t, s, "alice", "notes.txt", TierUser, "bob", PermsRead)
	if err := s.Ensure(ctx, "alice", Entry{Path: "notes.txt", Kind: KindFile, Size: 999, Mod: time.Now()}); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	entries, _ := s.Grants(ctx, "alice", "notes.txt")
	if len(entries) != 4 {
		t.Errorf("Ensure disturbed the record: entries = %+v", entries)
	}

	// A path the listing has not reached yet joins the store, so a grant
	// can attach to it right away.
	if err := s.Ensure(ctx, "alice", Entry{Path: "fresh/x.txt", Kind: KindFile, Size: 5}); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	grant(t, s, "alice", "fresh/x.txt", TierUser, "bob", PermsWrite)
	if ok, _ := s.CanAccess(ctx, NewActorClaims("bob"), "alice", "fresh/x.txt", PermsRead); !ok {
		t.Error("the grant on the ensured path should answer")
	}
}

func TestSharedWithUnionsFolderAndFileGrants(t *testing.T) {
	ctx := context.Background()
	s := NewMemoryStore()
	seedSync(t, s, "alice")

	// Read on the folder, write on one file below: the file is writable,
	// the folder entry stays read.
	grant(t, s, "alice", "docs", TierUser, "bob", PermsRead)
	grant(t, s, "alice", "docs/plan.md", TierUser, "bob", PermsWrite)
	shared, err := s.SharedWith(ctx, NewActorClaims("bob"))
	if err != nil {
		t.Fatalf("SharedWith: %v", err)
	}
	perms := map[string]string{}
	for _, e := range shared {
		perms[e.Path] = e.Perms
	}
	if perms["docs"] != PermsRead {
		t.Errorf("docs perms = %q, want read", perms["docs"])
	}
	if perms["docs/plan.md"] != PermsWrite {
		t.Errorf("docs/plan.md perms = %q, want write (the union)", perms["docs/plan.md"])
	}
}
