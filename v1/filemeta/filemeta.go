// Package filemeta stores the access metadata of the workspace files: which
// user owns a path, and whom the owner granted access to.
//
// The access model is the house one: every record carries a metadata.access
// array of {type, id} entries, the type one of the nine permission codes —
// OR/OW/OD for the user tier, GR/GW/GD for the group tier, XR/XW/XD for the
// other tier (see pkg/perm) — and the id the user, the group, or "*" for
// public. The access checks run the house filter (internal/share): the
// permission filter for the acting claims is merged into every query, so a
// grant is honoured the way every house service honours one.
//
// The filesystem stays the source of truth for content and existence — the
// records below describe paths that exist on disk, synced from the workspace
// listing — while the store holds what the disk cannot: the access entries
// the owner sets through the share endpoints. An access check unions the
// entries on a path with the entries on every ancestor directory, so a grant
// on a folder covers everything below it, present and future.
package filemeta

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	share "github.com/averios-gmbh/magma/internal/share"
	houseperm "github.com/averios-gmbh/magma/pkg/perm"
)

// AppName namespaces the records the way the session store does: one database
// can hold the metadata of several services without mixing.
const AppName = "magma"

// TenantID is the fixed tenant every record carries. The house permission
// filter matches metadata.tenant_id against the claims' tenant ids; the
// service runs without a tenant concept, so the records and the claims
// adapter agree on this one.
const TenantID = "magma"

// The kinds a record describes.
const (
	KindFile = "file"
	KindDir  = "dir"
)

// The permissions a grant carries. The ladder stacks: write covers read,
// delete covers write — a grant of the stronger permission stores the codes
// of the weaker ones with it, the way the owner's default access carries
// OR, OW and OD together.
const (
	PermsRead   = "read"
	PermsWrite  = "write"
	PermsDelete = "delete"
)

// The grantee tiers a share can name. User grants carry the O codes with the
// grantee's id, group grants the G codes with the group id, public grants
// the X codes with the id "*".
const (
	TierUser   = "user"
	TierGroup  = "group"
	TierPublic = "public"
)

// The public id: an X entry with this id matches every actor.
const PublicID = "*"

// ErrBadPerms reports a grant whose permission is neither read, write nor
// delete. ErrBadTier reports a grant whose grantee tier is not user, group
// or public. ErrBadAccess reports an entry whose type is not one of the
// nine codes or whose id is empty.
var (
	ErrBadPerms  = errors.New("filemeta: permissions must be read, write or delete")
	ErrBadTier   = errors.New("filemeta: grantee type must be user, group or public")
	ErrBadAccess = errors.New("filemeta: access entries carry one of OR OW OD GR GW GD XR XW XD and an id")
)

// Entry is one path of a workspace listing as the disk reports it.
type Entry struct {
	// Path is the path relative to the user's workspace, slash-separated.
	Path string
	// Kind is KindFile or KindDir.
	Kind string
	// Size is the file size in bytes; zero for a directory.
	Size int64
	// Mod is the disk modification time. Zero means "now".
	Mod time.Time
}

// Store is the workspace file metadata store. Two implementations ride along:
// MongoStore persists the records, MemoryStore keeps them in the process (the
// tests run on it, and it doubles as the reference for the semantics). A nil
// Store means the metadata is off: every workspace is owner-only and no
// cross-user access can exist.
type Store interface {
	// Sync makes the store match one user's workspace listing: it upserts
	// every entry — size, kind and mod time, never the access entries — and
	// removes the records whose paths are gone from the disk, entries and
	// all. The listing is the guaranteed reconciliation: a file the agent
	// wrote becomes shareable the moment the owner's panel lists the
	// workspace. A record the store inserts carries the owner's default
	// access.
	Sync(ctx context.Context, userID string, entries []Entry) error
	// Touch records or refreshes the given paths without removing anything
	// else — what a write endpoint calls after it stored a file. The
	// ancestor directories of every entry are recorded too when they have
	// no record yet, so a grant on a later-created sibling still resolves.
	Touch(ctx context.Context, owner, actor string, entries []Entry) error
	// Ensure records a path that has no record yet, from the facts the disk
	// reports; an existing record is left exactly as it is. The share
	// endpoint calls it before granting, so a grant attaches to a path the
	// listing has not synced yet without disturbing its trail.
	Ensure(ctx context.Context, owner string, e Entry) error
	// CanAccess reports whether the claims hold perm on owner's path: the
	// owner holds everything, anyone else needs an access entry on the path
	// or on one of its ancestor directories. The store merges the house
	// permission filter for the needed bits into the query automatically.
	CanAccess(ctx context.Context, actor share.Claims, owner, path, perm string) (bool, error)
	// Grants returns the direct access entries of one path; a path without
	// a record holds none.
	Grants(ctx context.Context, owner, path string) ([]share.Access, error)
	// Grant adds the given access entries to a path, replacing the entries
	// of the same {type, id}. The path must have a record — the share
	// endpoint records it from the disk before granting.
	Grant(ctx context.Context, owner, path string, access ...share.Access) error
	// Revoke removes one access entry from a path and reports whether it
	// existed.
	Revoke(ctx context.Context, owner, path string, access share.Access) (bool, error)
	// SharedWith lists every path the claims hold access to — the direct
	// entries and the entries they inherit down to — sorted by owner and
	// path. The actor's own workspace never appears.
	SharedWith(ctx context.Context, actor share.Claims) ([]SharedEntry, error)
}

// SharedEntry is one path granted to an actor, with the permission that
// applies after inheritance — the strongest of the entries on the path and
// on its ancestor directories that match the actor.
type SharedEntry struct {
	// Owner is the user whose workspace holds the path.
	Owner string `json:"owner"`
	// Path is the path relative to the owner's workspace.
	Path string `json:"path"`
	// Kind is KindFile or KindDir.
	Kind string `json:"kind"`
	// Perms is the effective permission: read, write or delete.
	Perms string `json:"perms"`
	// Size is the file size in bytes; zero for a directory.
	Size int64 `json:"size"`
	// Updated is when the record was last written.
	Updated time.Time `json:"updated"`
}

// NormalizePerms trims and validates a permission value.
func NormalizePerms(perms string) (string, error) {
	perms = strings.TrimSpace(perms)
	switch perms {
	case PermsRead, PermsWrite, PermsDelete:
		return perms, nil
	default:
		return "", fmt.Errorf("%w: %q", ErrBadPerms, perms)
	}
}

// NormalizeTier trims and validates a grantee tier.
func NormalizeTier(tier string) (string, error) {
	tier = strings.TrimSpace(tier)
	switch tier {
	case TierUser, TierGroup, TierPublic:
		return tier, nil
	default:
		return "", fmt.Errorf("%w: %q", ErrBadTier, tier)
	}
}

// Codes reports the house permission code a tier × permission grant stores:
// the O codes for the user tier, the G codes for the group tier, the X codes
// for the other tier.
func Codes(tier, perms string) (string, error) {
	tier, err := NormalizeTier(tier)
	if err != nil {
		return "", err
	}
	perms, err = NormalizePerms(perms)
	if err != nil {
		return "", err
	}
	switch tier {
	case TierUser:
		switch perms {
		case PermsRead:
			return "OR", nil
		case PermsWrite:
			return "OW", nil
		default:
			return "OD", nil
		}
	case TierGroup:
		switch perms {
		case PermsRead:
			return "GR", nil
		case PermsWrite:
			return "GW", nil
		default:
			return "GD", nil
		}
	default:
		switch perms {
		case PermsRead:
			return "XR", nil
		case PermsWrite:
			return "XW", nil
		default:
			return "XD", nil
		}
	}
}

// GrantEntries returns the access entries a share of tier × perms stores.
// The ladder stacks — write carries read with it, delete carries write — so
// a write grant on the user tier stores {OR, id} and {OW, id}, a delete
// grant all three. The public id is "*"; every other tier names the grantee.
func GrantEntries(tier, id, perms string) ([]share.Access, error) {
	tier, err := NormalizeTier(tier)
	if err != nil {
		return nil, err
	}
	perms, err = NormalizePerms(perms)
	if err != nil {
		return nil, err
	}
	id = strings.TrimSpace(id)
	switch tier {
	case TierPublic:
		id = PublicID
	case TierUser, TierGroup:
		if id == "" || id == PublicID {
			return nil, fmt.Errorf("%w: the %s tier needs a grantee id", ErrBadTier, tier)
		}
	}
	// The ladder: the codes of the granted permission and every one below
	// it, read first — write carries read, delete carries write.
	order := []string{PermsRead, PermsWrite, PermsDelete}
	at := 0
	for i, p := range order {
		if p == perms {
			at = i
			break
		}
	}
	out := make([]share.Access, 0, at+1)
	for _, p := range order[:at+1] {
		code, err := Codes(tier, p)
		if err != nil {
			return nil, err
		}
		out = append(out, share.Access{Type: code, Id: id})
	}
	return out, nil
}

// NormalizeAccess trims and validates one access entry: the type one of the
// nine codes, the id not empty.
func NormalizeAccess(a share.Access) (share.Access, error) {
	a.Type = strings.TrimSpace(strings.ToUpper(a.Type))
	a.Id = strings.TrimSpace(a.Id)
	switch houseperm.ToPermValue(a.Type, nil) {
	case houseperm.OwnerReadPerm, houseperm.OwnerWritePerm, houseperm.OwnerDeletePerm,
		houseperm.GroupReadPerm, houseperm.GroupWritePerm, houseperm.GroupDeletePerm,
		houseperm.OtherReadPerm, houseperm.OtherWritePerm, houseperm.OtherDeletePerm:
	default:
		return share.Access{}, fmt.Errorf("%w: %q", ErrBadAccess, a.Type)
	}
	if a.Id == "" {
		return share.Access{}, ErrBadAccess
	}
	return a, nil
}

// DefaultAccess returns the access entries a new record of owner carries: the
// owner trio, OR OW and OD with the owner's id — the house default on
// insert.
func DefaultAccess(owner string) []share.Access {
	return []share.Access{
		{Type: "OR", Id: owner},
		{Type: "OW", Id: owner},
		{Type: "OD", Id: owner},
	}
}

// PermBits maps a permission string to the house permission bits it needs:
// read the read bits of every tier, write the write bits, delete the delete
// bits. The store feeds them to the house filter, which encodes them into the
// codes of the $elemMatch clauses.
func PermBits(perms string) (houseperm.Permissions, error) {
	perms, err := NormalizePerms(perms)
	if err != nil {
		return 0, err
	}
	switch perms {
	case PermsRead:
		return houseperm.OwnerReadPerm | houseperm.GroupReadPerm | houseperm.OtherReadPerm, nil
	case PermsWrite:
		return houseperm.OwnerWritePerm | houseperm.GroupWritePerm | houseperm.OtherWritePerm, nil
	default:
		return houseperm.OwnerDeletePerm | houseperm.GroupDeletePerm | houseperm.OtherDeletePerm, nil
	}
}

// EntryMatches reports whether the claims hold the access entry: an O entry
// with the actor's user id, a G entry with one of the actor's group ids, an
// X entry with the public id.
func EntryMatches(a share.Access, actor share.Claims) bool {
	if a.Type == "" {
		return false
	}
	switch a.Type[0] {
	case 'O':
		return actor.GetUserId() != "" && a.Id == actor.GetUserId()
	case 'G':
		for _, g := range actor.GetGroupIds() {
			if g != "" && a.Id == g {
				return true
			}
		}
		return false
	case 'X':
		return a.Id == PublicID
	default:
		return false
	}
}

// StrongestPerms reports the strongest permission of the access entries:
// delete over write over read, and the empty string when no entry matches.
func StrongestPerms(entries []share.Access, actor share.Claims) string {
	have := houseperm.NoPermissions
	for _, a := range entries {
		if EntryMatches(a, actor) {
			have |= houseperm.ToPermValue(a.Type, nil)
		}
	}
	switch {
	case have&houseperm.DeletePerm > 0:
		return PermsDelete
	case have&houseperm.WritePerm > 0:
		return PermsWrite
	case have&houseperm.ReadPerm > 0:
		return PermsRead
	default:
		return ""
	}
}

// sortShared orders a shared listing by owner and path, the way both stores
// report it.
func sortShared(out []SharedEntry) {
	sort.Slice(out, func(i, j int) bool {
		if out[i].Owner != out[j].Owner {
			return out[i].Owner < out[j].Owner
		}
		return out[i].Path < out[j].Path
	})
}

// Ancestors returns the ancestor directory paths of a relative path, nearest
// first: "a/b/c" yields ["a/b", "a"]. The workspace root has no path, so the
// chain stops at the top directory.
func Ancestors(path string) []string {
	var out []string
	for {
		i := strings.LastIndex(path, "/")
		if i <= 0 {
			return out
		}
		path = path[:i]
		out = append(out, path)
	}
}
