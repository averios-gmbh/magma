// Mongo session storage for the agent harness.
//
// The ADK runner keeps its conversations in a session.Service. The harness
// defaults to the in-memory service, which loses every conversation when the
// process restarts and isolates one harness from the next. The service here
// stores them in MongoDB instead, so a conversation survives a restart and is
// shared between harnesses — a change of the settings builds a new harness,
// but the sessions stay where they are.
//
// One document holds one conversation: its identity (app, user, session), the
// session state, the app and user state, and the events as JSON. The events
// hold the model responses and the tool calls, so the agent resumes with its
// full context, not just the text a client shows.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"slices"
	"strings"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"google.golang.org/adk/platform"
	adksession "google.golang.org/adk/session"
)

// MongoSessionService is a session.Service backed by a MongoDB collection.
//
// It is safe for concurrent use within one process. A deployment that runs
// more than one replica writes one conversation from more than one process,
// where the last write wins; a single writer per session (one user, one chat)
// is what the chat endpoint produces.
type MongoSessionService struct {
	coll *mongo.Collection

	mu sync.Mutex
}

// NewMongoSessionService builds the store over a collection and ensures the
// index the lookups use.
func NewMongoSessionService(ctx context.Context, coll *mongo.Collection) (*MongoSessionService, error) {
	if coll == nil {
		return nil, errors.New("agent: a collection is required for the sessions")
	}

	_, err := coll.Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys: bson.D{
			{Key: "app_name", Value: 1},
			{Key: "user_id", Value: 1},
			{Key: "session_id", Value: 1},
		},
		Options: options.Index().SetUnique(true).SetName("session_key"),
	})
	if err != nil {
		return nil, fmt.Errorf("agent: index the sessions: %w", err)
	}

	return &MongoSessionService{coll: coll}, nil
}

// mongoSessionDoc is one conversation as it is stored.
type mongoSessionDoc struct {
	AppName   string `bson:"app_name"`
	UserID    string `bson:"user_id"`
	SessionID string `bson:"session_id"`

	// Title is the name the desk gave the conversation; empty means the
	// first user turn names it.
	Title string `bson:"title,omitempty"`

	// Folder is the path of the folder the conversation sits in within the
	// hierarchy of the user; empty means the root.
	Folder string `bson:"folder,omitempty"`

	// State is the session state, AppState and UserState the shared state.
	// The keys carry no prefix; the prefixes are put back on read.
	State     map[string]any `bson:"state,omitempty"`
	AppState  map[string]any `bson:"app_state,omitempty"`
	UserState map[string]any `bson:"user_state,omitempty"`

	// Events are the events of the conversation, each encoded as JSON. The
	// event holds model responses, tool calls and their results, so the
	// agent resumes with its full context.
	Events []string `bson:"events,omitempty"`

	CreateTime time.Time `bson:"create_time"`
	UpdateTime time.Time `bson:"update_time"`
}

func sessionKey(appName, userID, sessionID string) bson.D {
	return bson.D{
		{Key: "app_name", Value: appName},
		{Key: "user_id", Value: userID},
		{Key: "session_id", Value: sessionID},
	}
}

// Create stores a new conversation. The session id is generated when the
// request does not name one.
func (s *MongoSessionService) Create(ctx context.Context, req *adksession.CreateRequest) (*adksession.CreateResponse, error) {
	if req.AppName == "" || req.UserID == "" {
		return nil, fmt.Errorf("agent: app_name and user_id are required")
	}

	sessionID := req.SessionID
	if sessionID == "" {
		sessionID = platform.NewUUID(ctx)
	}

	appDelta, userDelta, sessionDelta := extractStateDeltas(req.State)
	now := platform.Now(ctx)
	doc := mongoSessionDoc{
		AppName:    req.AppName,
		UserID:     req.UserID,
		SessionID:  sessionID,
		State:      sessionDelta,
		AppState:   appDelta,
		UserState:  userDelta,
		CreateTime: now,
		UpdateTime: now,
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if _, err := s.coll.InsertOne(ctx, doc); err != nil {
		if mongo.IsDuplicateKeyError(err) {
			return nil, fmt.Errorf("agent: session %q already exists", sessionID)
		}
		return nil, fmt.Errorf("agent: create the session: %w", err)
	}

	merged := mergeStates(doc.AppState, doc.UserState, doc.State)
	return &adksession.CreateResponse{Session: newMongoSession(doc, merged, nil)}, nil
}

// Get returns a conversation, its state merged from the app, the user and the
// session state.
func (s *MongoSessionService) Get(ctx context.Context, req *adksession.GetRequest) (*adksession.GetResponse, error) {
	if req.AppName == "" || req.UserID == "" || req.SessionID == "" {
		return nil, fmt.Errorf("agent: app_name, user_id and session_id are required")
	}

	var doc mongoSessionDoc
	err := s.coll.FindOne(ctx, sessionKey(req.AppName, req.UserID, req.SessionID)).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, fmt.Errorf("%w: %q", adksession.ErrNotFound, req.SessionID)
	}
	if err != nil {
		return nil, fmt.Errorf("agent: read the session: %w", err)
	}

	events, err := decodeEvents(doc.Events)
	if err != nil {
		return nil, err
	}
	events = recentEvents(events, req.NumRecentEvents, req.After)

	merged := mergeStates(doc.AppState, doc.UserState, doc.State)
	return &adksession.GetResponse{Session: newMongoSession(doc, merged, events)}, nil
}

// List returns the conversations of an app, the most recently active last.
func (s *MongoSessionService) List(ctx context.Context, req *adksession.ListRequest) (*adksession.ListResponse, error) {
	if req.AppName == "" {
		return nil, fmt.Errorf("agent: app_name is required")
	}

	filter := bson.D{{Key: "app_name", Value: req.AppName}}
	if req.UserID != "" {
		filter = append(filter, bson.E{Key: "user_id", Value: req.UserID})
	}
	cursor, err := s.coll.Find(ctx, filter, options.Find().SetSort(bson.D{
		{Key: "update_time", Value: 1},
		{Key: "user_id", Value: 1},
		{Key: "session_id", Value: 1},
	}))
	if err != nil {
		return nil, fmt.Errorf("agent: list the sessions: %w", err)
	}
	defer cursor.Close(ctx)

	sessions := make([]adksession.Session, 0)
	for cursor.Next(ctx) {
		var doc mongoSessionDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, fmt.Errorf("agent: decode a session: %w", err)
		}
		merged := mergeStates(doc.AppState, doc.UserState, doc.State)
		sessions = append(sessions, newMongoSession(doc, merged, nil))
	}
	if err := cursor.Err(); err != nil {
		return nil, fmt.Errorf("agent: list the sessions: %w", err)
	}

	return &adksession.ListResponse{Sessions: sessions}, nil
}

// Delete removes a conversation.
func (s *MongoSessionService) Delete(ctx context.Context, req *adksession.DeleteRequest) error {
	if req.AppName == "" || req.UserID == "" || req.SessionID == "" {
		return fmt.Errorf("agent: app_name, user_id and session_id are required")
	}

	_, err := s.coll.DeleteOne(ctx, sessionKey(req.AppName, req.UserID, req.SessionID))
	if err != nil {
		return fmt.Errorf("agent: delete the session: %w", err)
	}
	return nil
}

// Summaries lists the conversations of a user, the most recent first, each
// with its title, its folder and the number of turns. It is the fast path of
// [SessionCatalog]; the title is the stored one, or the first user turn.
func (s *MongoSessionService) Summaries(ctx context.Context, appName, userID string) ([]SessionSummary, error) {
	filter := bson.D{{Key: "app_name", Value: appName}}
	if userID != "" {
		filter = append(filter, bson.E{Key: "user_id", Value: userID})
	}

	cursor, err := s.coll.Find(ctx, filter, options.Find().SetSort(bson.D{{Key: "update_time", Value: -1}}))
	if err != nil {
		return nil, fmt.Errorf("agent: list the sessions: %w", err)
	}
	defer cursor.Close(ctx)

	summaries := make([]SessionSummary, 0)
	for cursor.Next(ctx) {
		var doc mongoSessionDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, fmt.Errorf("agent: decode a session: %w", err)
		}

		summary := SessionSummary{ID: doc.SessionID, Title: doc.Title, Folder: doc.Folder, UpdatedAt: doc.UpdateTime}
		events, err := decodeEvents(doc.Events)
		if err != nil {
			return nil, err
		}
		for _, event := range events {
			if message, ok := messageOf(event); ok {
				summary.Messages++
				if summary.Title == "" && message.Role == "user" {
					summary.Title = firstLine(message.Text, 80)
				}
			}
		}
		summaries = append(summaries, summary)
	}
	if err := cursor.Err(); err != nil {
		return nil, fmt.Errorf("agent: list the sessions: %w", err)
	}
	return summaries, nil
}

// SetTitle stores the name of a conversation.
func (s *MongoSessionService) SetTitle(ctx context.Context, appName, userID, sessionID, title string) error {
	result, err := s.coll.UpdateOne(ctx, sessionKey(appName, userID, sessionID),
		bson.D{{Key: "$set", Value: bson.D{{Key: "title", Value: title}}}})
	if err != nil {
		return fmt.Errorf("agent: set the title: %w", err)
	}
	if result.MatchedCount == 0 {
		return fmt.Errorf("%w: %q", adksession.ErrNotFound, sessionID)
	}
	return nil
}

// SetFolder places a conversation in the folder hierarchy: the path names
// the folder, the empty path the root.
func (s *MongoSessionService) SetFolder(ctx context.Context, appName, userID, sessionID, folder string) error {
	result, err := s.coll.UpdateOne(ctx, sessionKey(appName, userID, sessionID),
		bson.D{{Key: "$set", Value: bson.D{{Key: "folder", Value: folder}}}})
	if err != nil {
		return fmt.Errorf("agent: set the folder: %w", err)
	}
	if result.MatchedCount == 0 {
		return fmt.Errorf("%w: %q", adksession.ErrNotFound, sessionID)
	}
	return nil
}

// AppendEvent adds a turn to a conversation and folds its state delta into the
// stored state.
func (s *MongoSessionService) AppendEvent(ctx context.Context, curSession adksession.Session, event *adksession.Event) error {
	if curSession == nil {
		return errors.New("agent: session is nil")
	}
	if event == nil {
		return errors.New("agent: event is nil")
	}
	if event.Partial {
		return nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	key := sessionKey(curSession.AppName(), curSession.UserID(), curSession.ID())
	var doc mongoSessionDoc
	err := s.coll.FindOne(ctx, key).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return fmt.Errorf("%w: %q, cannot apply event", adksession.ErrNotFound, curSession.ID())
	}
	if err != nil {
		return fmt.Errorf("agent: read the session: %w", err)
	}

	encoded, err := json.Marshal(trimTempDelta(event))
	if err != nil {
		return fmt.Errorf("agent: encode the event: %w", err)
	}

	appDelta, userDelta, sessionDelta := extractStateDeltas(event.Actions.StateDelta)
	doc.AppState = mergeMap(doc.AppState, appDelta)
	doc.UserState = mergeMap(doc.UserState, userDelta)
	doc.State = mergeMap(doc.State, sessionDelta)
	doc.Events = append(doc.Events, string(encoded))
	doc.UpdateTime = event.Timestamp

	if _, err := s.coll.ReplaceOne(ctx, key, doc); err != nil {
		return fmt.Errorf("agent: store the event: %w", err)
	}

	// Keep the session object the runner holds in step with the stored one: the
	// runner reads its events back to build the next model request, so a
	// stored-only update would hide the turn from the model. The in-memory
	// service mutates the same object; this is the equivalent here.
	if session, ok := curSession.(*mongoSession); ok {
		session.append(event, sessionDelta)
	}
	return nil
}

// mongoSession is one conversation the store returned.
type mongoSession struct {
	appName   string
	userID    string
	sessionID string
	state     *mongoState
	events    mongoEvents
	updatedAt time.Time
}

func newMongoSession(doc mongoSessionDoc, state map[string]any, events []*adksession.Event) *mongoSession {
	return &mongoSession{
		appName:   doc.AppName,
		userID:    doc.UserID,
		sessionID: doc.SessionID,
		state:     &mongoState{state: state},
		events:    mongoEvents(events),
		updatedAt: doc.UpdateTime,
	}
}

func (s *mongoSession) ID() string              { return s.sessionID }
func (s *mongoSession) AppName() string         { return s.appName }
func (s *mongoSession) UserID() string          { return s.userID }
func (s *mongoSession) State() adksession.State { return s.state }
func (s *mongoSession) Events() adksession.Events {
	return s.events
}
func (s *mongoSession) LastUpdateTime() time.Time { return s.updatedAt }

// append adds an event to the session object and folds its session state in.
// It mirrors what the in-memory service does, so the object the runner holds
// carries the turn the model is asked about.
func (s *mongoSession) append(event *adksession.Event, sessionDelta map[string]any) {
	s.events = append(s.events, trimTempDelta(event))
	s.updatedAt = event.Timestamp
	if len(sessionDelta) == 0 {
		return
	}
	s.state.mu.Lock()
	defer s.state.mu.Unlock()
	if s.state.state == nil {
		s.state.state = map[string]any{}
	}
	for key, value := range sessionDelta {
		s.state.state[key] = value
	}
}

// mongoState is the key-value state of a conversation.
type mongoState struct {
	mu    sync.RWMutex
	state map[string]any
}

func (s *mongoState) Get(key string) (any, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	value, ok := s.state[key]
	if !ok {
		return nil, adksession.ErrStateKeyNotExist
	}
	return value, nil
}

func (s *mongoState) Set(key string, value any) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.state[key] = value
	return nil
}

func (s *mongoState) All() iter.Seq2[string, any] {
	s.mu.RLock()
	copied := make(map[string]any, len(s.state))
	for key, value := range s.state {
		copied[key] = value
	}
	s.mu.RUnlock()

	return func(yield func(string, any) bool) {
		for key, value := range copied {
			if !yield(key, value) {
				return
			}
		}
	}
}

// mongoEvents is the event list of a conversation.
type mongoEvents []*adksession.Event

func (e mongoEvents) All() iter.Seq[*adksession.Event] {
	return func(yield func(*adksession.Event) bool) {
		for _, event := range e {
			if !yield(event) {
				return
			}
		}
	}
}

func (e mongoEvents) Len() int { return len(e) }

func (e mongoEvents) At(i int) *adksession.Event {
	if i >= 0 && i < len(e) {
		return e[i]
	}
	return nil
}

/* --------------------------------- helpers -------------------------------- */

// extractStateDeltas splits a state delta into the app, the user and the
// session state, by the prefixes of the keys. The temporary keys are dropped.
func extractStateDeltas(delta map[string]any) (app, user, session map[string]any) {
	app = map[string]any{}
	user = map[string]any{}
	session = map[string]any{}
	for key, value := range delta {
		switch {
		case strings.HasPrefix(key, adksession.KeyPrefixApp):
			app[strings.TrimPrefix(key, adksession.KeyPrefixApp)] = value
		case strings.HasPrefix(key, adksession.KeyPrefixUser):
			user[strings.TrimPrefix(key, adksession.KeyPrefixUser)] = value
		case strings.HasPrefix(key, adksession.KeyPrefixTemp):
			// A temporary key is never persisted.
		default:
			session[key] = value
		}
	}
	return app, user, session
}

// mergeStates joins the app, the user and the session state into the state a
// caller reads, putting the prefixes back on the app and the user keys.
func mergeStates(app, user, session map[string]any) map[string]any {
	merged := make(map[string]any, len(app)+len(user)+len(session))
	for key, value := range session {
		merged[key] = value
	}
	for key, value := range app {
		merged[adksession.KeyPrefixApp+key] = value
	}
	for key, value := range user {
		merged[adksession.KeyPrefixUser+key] = value
	}
	return merged
}

// mergeMap copies the delta into the base and returns the base.
func mergeMap(base, delta map[string]any) map[string]any {
	if base == nil {
		base = map[string]any{}
	}
	for key, value := range delta {
		base[key] = value
	}
	return base
}

// trimTempDelta returns the event without its temporary state keys.
func trimTempDelta(event *adksession.Event) *adksession.Event {
	if len(event.Actions.StateDelta) == 0 {
		return event
	}

	filtered := make(map[string]any, len(event.Actions.StateDelta))
	for key, value := range event.Actions.StateDelta {
		if !strings.HasPrefix(key, adksession.KeyPrefixTemp) {
			filtered[key] = value
		}
	}
	if len(filtered) == len(event.Actions.StateDelta) {
		return event
	}

	copied := *event
	copied.Actions.StateDelta = filtered
	return &copied
}

// decodeEvents decodes the stored events.
func decodeEvents(raw []string) ([]*adksession.Event, error) {
	events := make([]*adksession.Event, 0, len(raw))
	for _, encoded := range raw {
		var event adksession.Event
		if err := json.Unmarshal([]byte(encoded), &event); err != nil {
			return nil, fmt.Errorf("agent: decode an event: %w", err)
		}
		events = append(events, &event)
	}
	return events, nil
}

// recentEvents keeps the events at or after a time, then the most recent ones.
func recentEvents(events []*adksession.Event, numRecent int, after time.Time) []*adksession.Event {
	limit := len(events)
	if numRecent > 0 {
		limit = min(limit, numRecent)
	}
	kept := make([]*adksession.Event, 0, limit)
	for i := len(events) - 1; i >= 0 && len(kept) < limit; i-- {
		if !after.IsZero() && events[i].Timestamp.Before(after) {
			continue
		}
		kept = append(kept, events[i])
	}
	slices.Reverse(kept)
	return kept
}

var _ adksession.Service = (*MongoSessionService)(nil)
var _ SessionCatalog = (*MongoSessionService)(nil)
