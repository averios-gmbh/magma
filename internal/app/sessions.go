package app

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/averios-gmbh/magma/internal/api/rest"
	"github.com/averios-gmbh/magma/internal/filemeta"
	"github.com/averios-gmbh/magma/internal/log"
	agent "github.com/averios-gmbh/magma/pkg/agent"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"google.golang.org/adk/session"
)

// SessionsConfig is the configuration of conversation persistence. The
// session store is what makes the Sessions panel outlive the process: stored
// conversations survive a restart, so a user can pick one up again — transcript,
// workspace files and the agent's context included.
type SessionsConfig struct {
	// MongoURI is the MongoDB connection string, e.g.
	// "mongodb://host:27017". Empty runs the sessions in memory only: they
	// die with the process.
	MongoURI string `mapstructure:"mongo_uri"`
	// MongoDatabase is the database holding the session collection. Empty
	// means magma.
	MongoDatabase string `mapstructure:"mongo_database"`
	// MongoCollection is the collection holding the conversations. Empty
	// means sessions.
	MongoCollection string `mapstructure:"mongo_collection"`
}

// sessionStoreTimeout bounds the connection attempt, so a configured but
// unreachable database does not stall the startup.
const sessionStoreTimeout = 5 * time.Second

// withDefaults fills every unset field with its safe default.
func (c SessionsConfig) withDefaults() SessionsConfig {
	if c.MongoDatabase == "" {
		c.MongoDatabase = "magma"
	}
	if c.MongoCollection == "" {
		c.MongoCollection = "sessions"
	}
	return c
}

// buildStores builds the two stores that ride on the Mongo connection: the
// session service the harness runs on and the workspace file metadata store
// the sharing endpoints check the grants on. One client backs both. An empty
// mongo_uri leaves the sessions in memory and the metadata off — owner-only
// workspaces — exactly the behaviour without a database. A configured store
// that cannot be reached is logged and falls back the same way, so the
// service still runs; a malformed URI, however, fails the startup: that is a
// configuration error the operator has to fix.
//
// The returned closer disconnects the database client and is never nil. The
// metadata store is nil when it is off.
func buildStores(ctx context.Context, sessCfg SessionsConfig, metaCollection string) (session.Service, filemeta.Store, func(), error) {
	noop := func() {}
	sessCfg = sessCfg.withDefaults()
	if strings.TrimSpace(metaCollection) == "" {
		metaCollection = rest.DefaultMetaCollection
	}
	if sessCfg.MongoURI == "" {
		log.Info("magma sessions: in-memory (conversations die with the process)")
		log.Info("magma file metadata: off — file sharing needs sessions.mongo_uri")
		return nil, nil, noop, nil
	}

	client, err := mongo.Connect(options.Client().
		ApplyURI(sessCfg.MongoURI).
		SetConnectTimeout(sessionStoreTimeout).
		SetServerSelectionTimeout(sessionStoreTimeout))
	if err != nil {
		return nil, nil, noop, fmt.Errorf("sessions: connect to %s: %w", sessCfg.MongoURI, err)
	}
	disconnect := func() {
		dctx, cancel := context.WithTimeout(context.Background(), sessionStoreTimeout)
		defer cancel()
		_ = client.Disconnect(dctx)
	}

	sctx, cancel := context.WithTimeout(ctx, sessionStoreTimeout)
	defer cancel()
	svc, err := agent.NewMongoSessionService(sctx,
		client.Database(sessCfg.MongoDatabase).Collection(sessCfg.MongoCollection))
	if err != nil {
		disconnect()
		log.Errorf(err, "magma sessions: the store at %s is unreachable; "+
			"conversations stay in-memory", sessCfg.MongoURI)
		return nil, nil, noop, nil
	}
	log.Infof("magma sessions: mongo %s/%s at %s",
		sessCfg.MongoDatabase, sessCfg.MongoCollection, sessCfg.MongoURI)

	// The metadata store rides on the same client: when it cannot be built
	// the sessions still run and only the sharing stays off.
	var meta filemeta.Store
	mctx, cancel := context.WithTimeout(ctx, sessionStoreTimeout)
	defer cancel()
	mstore, err := filemeta.NewMongoStore(mctx,
		client.Database(sessCfg.MongoDatabase).Collection(metaCollection))
	if err != nil {
		log.Errorf(err, "magma files: the metadata store in %s/%s is unreachable; "+
			"file sharing stays off", sessCfg.MongoDatabase, metaCollection)
	} else {
		meta = mstore
		log.Infof("magma files: metadata in mongo %s/%s",
			sessCfg.MongoDatabase, metaCollection)
	}
	return svc, meta, disconnect, nil
}
