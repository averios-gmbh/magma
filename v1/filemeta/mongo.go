package filemeta

import (
	"context"
	"errors"
	"fmt"
	"time"

	share "github.com/averios-gmbh/magma/internal/share"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// MongoStore keeps the records in a MongoDB collection, the house pattern of
// the session store: one indexed document per path, upserted from the
// workspace listing. The access entries ride with the record in
// metadata.access, so syncing the disk facts never touches them, and a
// record removed with its path takes them with it. The access checks run the
// house permission filter: the store merges the filter for the acting claims
// into the query pipeline automatically, the way every house store does.
type MongoStore struct {
	coll *mongo.Collection
}

// NewMongoStore builds the store over a collection, ensures the indexes the
// lookups use, and backfills the records that predate the access model with
// the owner's default access.
func NewMongoStore(ctx context.Context, coll *mongo.Collection) (*MongoStore, error) {
	if coll == nil {
		return nil, errors.New("filemeta: a collection is required")
	}
	if _, err := coll.Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys: bson.D{
			{Key: "app_name", Value: 1},
			{Key: "user_id", Value: 1},
			{Key: "path", Value: 1},
		},
		Options: options.Index().SetUnique(true).SetName("file_key"),
	}); err != nil {
		return nil, fmt.Errorf("filemeta: index the file records: %w", err)
	}
	if _, err := coll.Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys: bson.D{
			{Key: "app_name", Value: 1},
			{Key: "metadata.access.id", Value: 1},
		},
		Options: options.Index().SetName("file_access_key"),
	}); err != nil {
		return nil, fmt.Errorf("filemeta: index the access entries: %w", err)
	}
	// The index of the access model this service replaced: drop it when it
	// is there, so the collection carries the house shape only.
	_ = coll.Indexes().DropOne(ctx, "shared_key")
	if err := backfillAccess(ctx, coll); err != nil {
		return nil, fmt.Errorf("filemeta: backfill the access entries: %w", err)
	}
	return &MongoStore{coll: coll}, nil
}

var _ Store = (*MongoStore)(nil)

// metaDoc is the access metadata of one record, the house shape the
// permission filters read: the owner, the fixed tenant, and the access
// entries.
type metaDoc struct {
	Owner    string         `bson:"owner"`
	TenantID string         `bson:"tenant_id"`
	Access   []share.Access `bson:"access"`
}

// fileMetaDoc is one workspace path as the store knows it: the disk facts the
// listing reports, the trail of who last wrote it, and the access metadata.
type fileMetaDoc struct {
	AppName   string    `bson:"app_name"`
	UserID    string    `bson:"user_id"`
	Path      string    `bson:"path"`
	Kind      string    `bson:"kind"`
	Size      int64     `bson:"size"`
	ModTime   time.Time `bson:"mod_time"`
	UpdatedAt time.Time `bson:"updated_at"`
	UpdatedBy string    `bson:"updated_by"`
	Metadata  *metaDoc  `bson:"metadata,omitempty"`
}

func recordFilter(owner, path string) bson.M {
	return bson.M{"app_name": AppName, "user_id": owner, "path": path}
}

// defaultMetadata is the access metadata a record the store inserts carries:
// the owner, the fixed tenant, and the owner's default access entries.
func defaultMetadata(owner string) *metaDoc {
	return &metaDoc{Owner: owner, TenantID: TenantID, Access: DefaultAccess(owner)}
}

// upsertModel writes the disk facts of one entry. The access metadata is not
// part of the update: an existing record keeps it, a new one is inserted with
// the owner's default.
func upsertModel(owner string, e Entry, mod, now time.Time, actor string) mongo.WriteModel {
	return mongo.NewUpdateOneModel().
		SetFilter(recordFilter(owner, e.Path)).
		SetUpdate(bson.M{
			"$set": bson.M{
				"app_name":   AppName,
				"user_id":    owner,
				"path":       e.Path,
				"kind":       e.Kind,
				"size":       e.Size,
				"mod_time":   mod,
				"updated_at": now,
				"updated_by": actor,
			},
			"$setOnInsert": bson.M{"metadata": defaultMetadata(owner)},
		}).
		SetUpsert(true)
}

// ancestorModel records an ancestor directory when it has no record yet —
// $setOnInsert only, so an existing record is never overwritten.
func ancestorModel(owner, path string, now time.Time, actor string) mongo.WriteModel {
	return mongo.NewUpdateOneModel().
		SetFilter(recordFilter(owner, path)).
		SetUpdate(bson.M{"$setOnInsert": bson.M{
			"app_name":   AppName,
			"user_id":    owner,
			"path":       path,
			"kind":       KindDir,
			"size":       int64(0),
			"mod_time":   now,
			"updated_at": now,
			"updated_by": actor,
			"metadata":   defaultMetadata(owner),
		}}).
		SetUpsert(true)
}

// backfillAccess gives the records that predate the access model the owner's
// default access: the records the old store wrote carry no metadata at all,
// and the house filter honours an owner through the entries like any other
// actor. Idempotent — the filter only matches the records without them.
func backfillAccess(ctx context.Context, coll *mongo.Collection) error {
	_, err := coll.UpdateMany(ctx, bson.M{
		"app_name": AppName,
		"$or": []bson.M{
			{"metadata": bson.M{"$exists": false}},
			{"metadata.access": bson.M{"$exists": false}},
		},
	}, bson.A{
		bson.M{"$set": bson.M{
			"metadata": bson.M{
				"owner":     "$user_id",
				"tenant_id": TenantID,
				"access": bson.A{
					bson.M{"type": "OR", "id": "$user_id"},
					bson.M{"type": "OW", "id": "$user_id"},
					bson.M{"type": "OD", "id": "$user_id"},
				},
			},
		}},
	})
	return err
}

// Sync implements Store.Sync: read the owner's records, upsert the entries
// whose disk facts changed, remove the records whose paths the listing no
// longer holds. The access metadata rides with the record and is never
// touched by the sync.
func (s *MongoStore) Sync(ctx context.Context, userID string, entries []Entry) error {
	cursor, err := s.coll.Find(ctx, bson.M{"app_name": AppName, "user_id": userID})
	if err != nil {
		return fmt.Errorf("filemeta: read the file records: %w", err)
	}
	var docs []fileMetaDoc
	if err := cursor.All(ctx, &docs); err != nil {
		return fmt.Errorf("filemeta: decode the file records: %w", err)
	}
	byPath := make(map[string]fileMetaDoc, len(docs))
	for _, d := range docs {
		byPath[d.Path] = d
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	var writes []mongo.WriteModel
	listed := make([]string, 0, len(entries))
	for _, e := range entries {
		listed = append(listed, e.Path)
		mod := modTrunc(e.Mod)
		if old, ok := byPath[e.Path]; ok &&
			old.Kind == e.Kind && old.Size == e.Size && old.ModTime.Equal(mod) {
			// Unchanged on disk: keep the record as it is, with its
			// updated-by trail and its access entries.
			continue
		}
		writes = append(writes, upsertModel(userID, e, mod, now, userID))
	}
	// The paths the disk no longer holds are gone — the listing is the full
	// truth, so anything else the store holds for the user is stale.
	writes = append(writes, mongo.NewDeleteManyModel().SetFilter(bson.M{
		"app_name": AppName,
		"user_id":  userID,
		"path":     bson.M{"$nin": listed},
	}))
	if _, err := s.coll.BulkWrite(ctx, writes); err != nil {
		return fmt.Errorf("filemeta: sync the file records: %w", err)
	}
	return nil
}

// Touch implements Store.Touch.
func (s *MongoStore) Touch(ctx context.Context, owner, actor string, entries []Entry) error {
	now := time.Now().UTC().Truncate(time.Millisecond)
	var writes []mongo.WriteModel
	seen := make(map[string]bool, len(entries))
	for _, e := range entries {
		writes = append(writes, upsertModel(owner, e, modTrunc(e.Mod), now, actor))
		for _, a := range Ancestors(e.Path) {
			if seen[a] {
				continue
			}
			seen[a] = true
			writes = append(writes, ancestorModel(owner, a, now, actor))
		}
	}
	if len(writes) == 0 {
		return nil
	}
	if _, err := s.coll.BulkWrite(ctx, writes); err != nil {
		return fmt.Errorf("filemeta: record the written files: %w", err)
	}
	return nil
}

// Ensure implements Store.Ensure: $setOnInsert only, so a record that
// already exists is never touched.
func (s *MongoStore) Ensure(ctx context.Context, owner string, e Entry) error {
	now := time.Now().UTC().Truncate(time.Millisecond)
	_, err := s.coll.UpdateOne(ctx, recordFilter(owner, e.Path),
		bson.M{"$setOnInsert": bson.M{
			"app_name":   AppName,
			"user_id":    owner,
			"path":       e.Path,
			"kind":       e.Kind,
			"size":       e.Size,
			"mod_time":   modTrunc(e.Mod),
			"updated_at": now,
			"metadata":   defaultMetadata(owner),
		}},
		options.UpdateOne().SetUpsert(true))
	if err != nil {
		return fmt.Errorf("filemeta: record %s: %w", e.Path, err)
	}
	return nil
}

// CanAccess implements Store.CanAccess. The record filter narrows the query
// to the owner's tree; the house permission filter for the needed bits is
// merged into the pipeline automatically, the entries on the path and on its
// ancestor directories all in one $match — a grant on a folder covers
// everything below it.
func (s *MongoStore) CanAccess(ctx context.Context, actor share.Claims, owner, path, perm string) (bool, error) {
	if actor.GetUserId() == owner {
		return true, nil
	}
	bits, err := PermBits(perm)
	if err != nil {
		return false, err
	}
	paths := append([]string{path}, Ancestors(path)...)
	permFilter := share.MetadataPermissionFilter(actor, bits)
	pipeline := mongo.Pipeline{
		bson.D{{Key: "$match", Value: bson.D{
			{Key: "app_name", Value: AppName},
			{Key: "user_id", Value: owner},
			{Key: "path", Value: bson.M{"$in": paths}},
		}}},
		bson.D{{Key: "$match", Value: permFilter}},
		bson.D{{Key: "$limit", Value: 1}},
	}
	cursor, err := s.coll.Aggregate(ctx, pipeline)
	if err != nil {
		return false, fmt.Errorf("filemeta: check the access entries of %s: %w", path, err)
	}
	defer cursor.Close(ctx)
	return cursor.Next(ctx), nil
}

// Grants implements Store.Grants.
func (s *MongoStore) Grants(ctx context.Context, owner, path string) ([]share.Access, error) {
	var doc fileMetaDoc
	err := s.coll.FindOne(ctx, recordFilter(owner, path),
		options.FindOne().SetProjection(bson.M{"metadata": 1})).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return []share.Access{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("filemeta: read the access entries of %s: %w", path, err)
	}
	if doc.Metadata == nil {
		return []share.Access{}, nil
	}
	out := make([]share.Access, len(doc.Metadata.Access))
	copy(out, doc.Metadata.Access)
	return out, nil
}

// Grant implements Store.Grant. The access array is replaced as a whole — a
// grant edit is a single owner in a dialog, so the read-modify-write race is
// not worth an update pipeline.
func (s *MongoStore) Grant(ctx context.Context, owner, path string, access ...share.Access) error {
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
	meta, err := s.readMeta(ctx, owner, path)
	if err != nil {
		return err
	}
	for _, a := range entries {
		found := false
		for i := range meta.Access {
			if meta.Access[i].Type == a.Type && meta.Access[i].Id == a.Id {
				meta.Access[i] = a
				found = true
				break
			}
		}
		if !found {
			meta.Access = append(meta.Access, a)
		}
	}
	_, err = s.coll.UpdateOne(ctx, recordFilter(owner, path),
		bson.M{"$set": bson.M{"metadata": meta}})
	if err != nil {
		return fmt.Errorf("filemeta: grant %v on %s: %w", entries, path, err)
	}
	return nil
}

// Revoke implements Store.Revoke.
func (s *MongoStore) Revoke(ctx context.Context, owner, path string, access share.Access) (bool, error) {
	access, err := NormalizeAccess(access)
	if err != nil {
		return false, err
	}
	meta, err := s.readMeta(ctx, owner, path)
	if err != nil {
		if errors.Is(err, errNoRecord) {
			return false, nil
		}
		return false, err
	}
	out := meta.Access[:0:0]
	existed := false
	for _, a := range meta.Access {
		if a.Type == access.Type && a.Id == access.Id {
			existed = true
			continue
		}
		out = append(out, a)
	}
	if !existed {
		return false, nil
	}
	meta.Access = out
	if _, err := s.coll.UpdateOne(ctx, recordFilter(owner, path),
		bson.M{"$set": bson.M{"metadata": meta}}); err != nil {
		return false, fmt.Errorf("filemeta: revoke %v on %s: %w", access, path, err)
	}
	return true, nil
}

// errNoRecord reports a path the store holds no record for: a grant can only
// attach to a path the workspace knows.
var errNoRecord = errors.New("filemeta: no record")

// readMeta loads the access metadata of one path and refuses a path without
// a record. A record whose metadata predates the backfill starts from the
// owner's default.
func (s *MongoStore) readMeta(ctx context.Context, owner, path string) (*metaDoc, error) {
	var doc fileMetaDoc
	err := s.coll.FindOne(ctx, recordFilter(owner, path),
		options.FindOne().SetProjection(bson.M{"metadata": 1})).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, fmt.Errorf("%w: %s/%s", errNoRecord, owner, path)
	}
	if err != nil {
		return nil, fmt.Errorf("filemeta: read the access entries of %s: %w", path, err)
	}
	if doc.Metadata == nil {
		return defaultMetadata(owner), nil
	}
	return doc.Metadata, nil
}

// SharedWith implements Store.SharedWith. The root query finds the records
// whose access entries match the actor — an O entry with the actor's id, a G
// entry with one of its groups, an X entry with the public id — and names the
// owners whose trees to walk; every record of an owner then joins the listing
// when it or one of its ancestor directories holds a matching entry. The
// actor's own workspace never appears: its owner entries are the owner's, not
// a share.
func (s *MongoStore) SharedWith(ctx context.Context, actor share.Claims) ([]SharedEntry, error) {
	orClauses := bson.A{}
	if actor.GetUserId() != "" {
		orClauses = append(orClauses, bson.M{"id": actor.GetUserId()})
	}
	if groups := actor.GetGroupIds(); len(groups) > 0 {
		orClauses = append(orClauses, bson.M{"id": bson.M{"$in": groups}})
	}
	orClauses = append(orClauses, bson.M{"id": PublicID})
	cursor, err := s.coll.Find(ctx, bson.M{
		"app_name":           AppName,
		"metadata.tenant_id": bson.M{"$in": actor.GetTenantIds()},
		"metadata.access":    bson.M{"$elemMatch": bson.M{"$or": orClauses}},
	}, options.Find().SetProjection(bson.M{"user_id": 1}))
	if err != nil {
		return nil, fmt.Errorf("filemeta: read the access entries to %s: %w", actor.GetUserId(), err)
	}
	var roots []fileMetaDoc
	if err := cursor.All(ctx, &roots); err != nil {
		return nil, fmt.Errorf("filemeta: decode the access entries to %s: %w", actor.GetUserId(), err)
	}
	owners := make(map[string]bool, len(roots))
	for _, r := range roots {
		if r.UserID != actor.GetUserId() {
			owners[r.UserID] = true
		}
	}
	var out []SharedEntry
	for owner := range owners {
		cursor, err := s.coll.Find(ctx, bson.M{"app_name": AppName, "user_id": owner})
		if err != nil {
			return nil, fmt.Errorf("filemeta: read the workspace of %s: %w", owner, err)
		}
		var docs []fileMetaDoc
		if err := cursor.All(ctx, &docs); err != nil {
			return nil, fmt.Errorf("filemeta: decode the workspace of %s: %w", owner, err)
		}
		byPath := make(map[string]*metaDoc, len(docs))
		for i := range docs {
			if docs[i].Metadata != nil {
				byPath[docs[i].Path] = docs[i].Metadata
			}
		}
		for _, doc := range docs {
			entries := make([]share.Access, 0, 2)
			for _, p := range append([]string{doc.Path}, Ancestors(doc.Path)...) {
				if meta, ok := byPath[p]; ok {
					for _, a := range meta.Access {
						if EntryMatches(a, actor) {
							entries = append(entries, a)
						}
					}
				}
			}
			perms := StrongestPerms(entries, actor)
			if perms == "" {
				continue
			}
			out = append(out, SharedEntry{
				Owner:   owner,
				Path:    doc.Path,
				Kind:    doc.Kind,
				Perms:   perms,
				Size:    doc.Size,
				Updated: doc.UpdatedAt,
			})
		}
	}
	sortShared(out)
	return out, nil
}
