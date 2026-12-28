package app

import (
	"context"
	"net"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/averios-gmbh/magma/internal/filemeta"
	agent "github.com/averios-gmbh/magma/pkg/agent"
	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	adksession "google.golang.org/adk/session"
)

func TestSessionsConfigWithDefaults(t *testing.T) {
	got := SessionsConfig{}.withDefaults()
	if got.MongoDatabase != "magma" || got.MongoCollection != "sessions" {
		t.Errorf("defaults = %q/%q, want magma/sessions",
			got.MongoDatabase, got.MongoCollection)
	}
	got = SessionsConfig{MongoDatabase: "db", MongoCollection: "coll"}.withDefaults()
	if got.MongoDatabase != "db" || got.MongoCollection != "coll" {
		t.Errorf("explicit values were overwritten: %q/%q",
			got.MongoDatabase, got.MongoCollection)
	}
}

func TestBuildStoresEmptyURI(t *testing.T) {
	svc, meta, closeFn, err := buildStores(context.Background(), SessionsConfig{}, "workspace_files")
	if err != nil {
		t.Fatalf("empty uri: %v", err)
	}
	if svc != nil {
		t.Errorf("empty uri: service = %v, want nil (in-memory)", svc)
	}
	if meta != nil {
		t.Errorf("empty uri: metadata store = %v, want nil (sharing off)", meta)
	}
	if closeFn == nil {
		t.Error("the closer must never be nil")
	}
	closeFn()
}

// TestBuildStoresMongo round-trips a conversation and a file-metadata grant
// through a live MongoDB: create, get, summarize, delete; sync, grant,
// access-check, shared-with. SESSIONS_MONGO_URI names the store (credentials
// included); the test skips when no server answers on it, or when the server
// rejects the credentials, so a plain `go test ./...` stays green without
// infrastructure.
func TestBuildStoresMongo(t *testing.T) {
	uri := os.Getenv("SESSIONS_MONGO_URI")
	if uri == "" {
		uri = "mongodb://localhost:27017"
	}
	parsed, err := url.Parse(uri)
	if err != nil {
		t.Skipf("unparseable SESSIONS_MONGO_URI %q: %v", uri, err)
	}
	conn, err := net.DialTimeout("tcp", parsed.Host, 2*time.Second)
	if err != nil {
		t.Skipf("no mongodb on %s: %v", parsed.Host, err)
	}
	_ = conn.Close()

	coll := "magma_test_" + uuid.NewString()
	metaColl := coll + "_files"
	svc, meta, closeFn, err := buildStores(context.Background(), SessionsConfig{
		MongoURI:        uri,
		MongoDatabase:   "magma_test",
		MongoCollection: coll,
	}, metaColl)
	if err != nil {
		t.Fatalf("build the stores: %v", err)
	}
	if svc == nil {
		t.Skipf("no authorized mongodb on %s — the service fell back to in-memory", parsed.Host)
	}
	defer closeFn()
	if meta == nil {
		t.Skipf("no authorized mongodb on %s — the metadata store fell back to off", parsed.Host)
	}

	ctx := context.Background()
	created, err := svc.Create(ctx, &adksession.CreateRequest{
		AppName: "magma", UserID: "default", SessionID: "sess-persist-test",
	})
	if err != nil {
		t.Fatalf("create the session: %v", err)
	}
	if created.Session == nil || created.Session.ID() != "sess-persist-test" {
		t.Errorf("created session = %v, want id sess-persist-test", created.Session)
	}

	got, err := svc.Get(ctx, &adksession.GetRequest{
		AppName: "magma", UserID: "default", SessionID: "sess-persist-test",
	})
	if err != nil {
		t.Fatalf("get the session: %v", err)
	}
	if got.Session == nil || got.Session.ID() != "sess-persist-test" {
		t.Errorf("get returned %v", got.Session)
	}

	catalog, ok := svc.(agent.SessionCatalog)
	if !ok {
		t.Fatal("the mongo store should implement SessionCatalog")
	}
	summaries, err := catalog.Summaries(ctx, "magma", "default")
	if err != nil {
		t.Fatalf("summaries: %v", err)
	}
	if len(summaries) != 1 || summaries[0].ID != "sess-persist-test" {
		t.Errorf("summaries = %+v, want the one created session", summaries)
	}

	if err := svc.Delete(ctx, &adksession.DeleteRequest{
		AppName: "magma", UserID: "default", SessionID: "sess-persist-test",
	}); err != nil {
		t.Fatalf("delete the session: %v", err)
	}

	// The metadata store on the same connection: sync the listing, grant a
	// folder, check the access through the inheritance, list it for the
	// grantee, and sweep the record with the path.
	mod := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	if err := meta.Sync(ctx, "alice", []filemeta.Entry{
		{Path: "docs", Kind: filemeta.KindDir, Mod: mod},
		{Path: "docs/plan.md", Kind: filemeta.KindFile, Size: 34, Mod: mod},
	}); err != nil {
		t.Fatalf("sync the metadata: %v", err)
	}
	bob := filemeta.NewActorClaims("bob")
	if ok, err := meta.CanAccess(ctx, bob, "alice", "docs/plan.md", filemeta.PermsRead); err != nil || ok {
		t.Fatalf("a stranger should not read before a grant: %v, %v", ok, err)
	}
	entries, err := filemeta.GrantEntries(filemeta.TierUser, "bob", filemeta.PermsRead)
	if err != nil {
		t.Fatalf("grant entries: %v", err)
	}
	if err := meta.Grant(ctx, "alice", "docs", entries...); err != nil {
		t.Fatalf("grant: %v", err)
	}
	if ok, err := meta.CanAccess(ctx, bob, "alice", "docs/plan.md", filemeta.PermsRead); err != nil || !ok {
		t.Errorf("the folder grant should cover the file: %v, %v", ok, err)
	}
	shared, err := meta.SharedWith(ctx, bob)
	if err != nil {
		t.Fatalf("shared with: %v", err)
	}
	if len(shared) != 2 {
		t.Errorf("SharedWith = %+v, want the folder and the file below it", shared)
	}
	if err := meta.Sync(ctx, "alice", []filemeta.Entry{
		{Path: "docs", Kind: filemeta.KindDir, Mod: mod},
	}); err != nil {
		t.Fatalf("sweep sync: %v", err)
	}
	shared, err = meta.SharedWith(ctx, bob)
	if err != nil {
		t.Fatalf("shared with after the sweep: %v", err)
	}
	if len(shared) != 1 || shared[0].Path != "docs" {
		t.Errorf("SharedWith after the sweep = %+v, want only the folder", shared)
	}

	// Clean up the test database.
	client, err := mongo.Connect(options.Client().ApplyURI(uri))
	if err != nil {
		t.Fatalf("connect for cleanup: %v", err)
	}
	defer func() { _ = client.Disconnect(ctx) }()
	if err := client.Database("magma_test").Drop(ctx); err != nil {
		t.Errorf("drop the test database: %v", err)
	}
}
