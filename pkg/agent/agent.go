// Package agent is a small harness for running a Google ADK agent in-process.
//
// It wires an llmagent to a runner and a session service, so a service can run
// an agent without building the plumbing itself: hand it a model, an
// instruction and tools, then call Run. The tools are what make the agent
// useful — function tools the caller writes, or an MCP toolset that reaches
// another service (for example the sales assistant) so the agent can fetch the
// data it reasons over.
//
// Nothing is read from a config file and no session is shared between calls:
// the harness owns its runner and its sessions. The model is an interface
// (model.LLM), so a caller can use Gemini (see GeminiModel) or any other
// implementation.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	adkagent "google.golang.org/adk/agent"
	"google.golang.org/adk/agent/llmagent"
	"google.golang.org/adk/model"
	"google.golang.org/adk/model/gemini"
	"google.golang.org/adk/platform"
	"google.golang.org/adk/runner"
	"google.golang.org/adk/session"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/mcptoolset"
	"google.golang.org/genai"
)

// Config configures the harness.
type Config struct {
	// Name identifies the agent. Required.
	Name string
	// Description is what the agent is; it is shown to the model.
	Description string
	// Instruction is the system prompt of the agent.
	Instruction string
	// Model drives the agent. Required.
	Model model.LLM
	// Tools are the function tools the agent may call.
	Tools []tool.Tool
	// Toolsets are tool collections, for example an MCP toolset.
	Toolsets []tool.Toolset
	// AppName groups the sessions. Empty means Name.
	AppName string
	// SessionService stores the sessions. Empty means in-memory.
	SessionService session.Service
	// MaxSteps caps the model calls of one turn. A tool loop that never
	// finishes otherwise runs until the model stops; the cap ends the turn
	// instead — on the last call it is allowed to make, the model is told the
	// turn ends and asked to offer continuing, and past the cap the turn ends
	// with a short note. Zero means the default (16).
	MaxSteps int
	// MaxContextTokens is the token budget of the prompt sent to the model.
	// A conversation that outgrows it is trimmed before the call: the tool
	// payloads are capped first, then the oldest turns are dropped whole, so
	// the endpoint never sees a request too large for its context window.
	// Zero means the harness default (DefaultMaxContextTokens); a negative
	// value disables the trimming and sends the whole history as it is.
	MaxContextTokens int
}

// Harness runs one agent.
type Harness struct {
	runner *runner.Runner
	app    string
	// agentName is the agent's name, the author of the events it writes.
	agentName string
	sessions  session.Service
	steps     *stepCounter
	metas     *metaStore
}

// stepCounter counts the model calls of one invocation, so the harness can cap
// a tool loop. Keyed by the invocation id; our RunEvents forgets the key when
// the invocation ends, so it never grows.
type stepCounter struct {
	mu     sync.Mutex
	counts map[string]int
}

func (s *stepCounter) increment(id string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.counts[id]++
	return s.counts[id]
}

func (s *stepCounter) forget(id string) {
	if id == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.counts, id)
}

const defaultMaxSteps = 16

// lastStepNudge is what the harness adds to the system instruction of the last
// model call a turn is allowed to make: the turn ends after this reply, so the
// model is told to wrap up by summarising the work and asking the user whether
// to continue, instead of starting tool work it cannot finish. The user's
// answer opens a new turn, which resumes the session with a fresh step budget.
const lastStepNudge = "This is the last model call the turn is allowed to make: the harness " +
	"ends the turn after this reply. Do not start new tool work. If the task is unfinished, " +
	"answer with a short summary of what is done and what remains, and ask the user whether " +
	"to continue."

// stepLimitExceeded is the answer a turn gets when it hits the step cap
// despite the nudge: the model kept working without finishing. The note names
// the way out — the user says continue, and a new turn resumes the work.
const stepLimitExceeded = "I stopped after too many steps without reaching an answer. " +
	"If the task is unfinished, say \"continue\" and I will pick it up where I left off."

// New builds the harness. It does not call the model; that happens on Run.
func New(config Config) (*Harness, error) {
	if config.Name == "" {
		return nil, errors.New("agent: name is required")
	}
	if config.Model == nil {
		return nil, errors.New("agent: model is required")
	}
	app := config.AppName
	if app == "" {
		app = config.Name
	}
	sessions := config.SessionService
	if sessions == nil {
		sessions = session.InMemoryService()
	}

	maxSteps := config.MaxSteps
	if maxSteps <= 0 {
		maxSteps = defaultMaxSteps
	}
	steps := &stepCounter{counts: map[string]int{}}
	// The step cap guards a tool loop that never finishes, and it does so in
	// two beats. On the last call the turn is still allowed to make, it adds
	// a nudge to the request: the model learns the turn ends after this reply
	// and, if the task is unfinished, wraps up by asking the user whether to
	// continue — a new turn resumes the work with a fresh budget. On the call
	// past the cap, when the model ignored the nudge and kept working, the
	// turn ends with the note instead of running forever.
	limit := func(ctx adkagent.CallbackContext, req *model.LLMRequest) (*model.LLMResponse, error) {
		step := steps.increment(ctx.InvocationID())
		if step > maxSteps {
			return &model.LLMResponse{
				Content:      genai.NewContentFromText(stepLimitExceeded, genai.RoleModel),
				TurnComplete: true,
				FinishReason: genai.FinishReasonStop,
			}, nil
		}
		if step == maxSteps {
			appendNudge(req)
		}
		return nil, nil
	}

	// A conversation that outgrows the model's context window would have its
	// turns refused by the endpoint; the trimmer keeps the prompt within the
	// budget. Zero takes the default; a negative budget sends the history as
	// it is.
	budget := config.MaxContextTokens
	if budget == 0 {
		budget = DefaultMaxContextTokens
	}
	callbacks := []llmagent.BeforeModelCallback{limit}
	if budget > 0 {
		callbacks = append(callbacks, contextTrimmer{budget: budget}.beforeModel)
	}

	instance, err := llmagent.New(llmagent.Config{
		Name:                 config.Name,
		Description:          config.Description,
		Instruction:          config.Instruction,
		Model:                config.Model,
		Tools:                config.Tools,
		Toolsets:             config.Toolsets,
		BeforeModelCallbacks: callbacks,
	})
	if err != nil {
		return nil, fmt.Errorf("agent: build the agent: %w", err)
	}

	run, err := runner.New(runner.Config{
		AppName:           app,
		Agent:             instance,
		SessionService:    sessions,
		AutoCreateSession: true,
	})
	if err != nil {
		return nil, fmt.Errorf("agent: build the runner: %w", err)
	}
	return &Harness{
		runner:    run,
		app:       app,
		agentName: config.Name,
		sessions:  sessions,
		steps:     steps,
		metas:     newMetaStore(),
	}, nil
}

// appendNudge adds the last-step nudge to the system instruction of one
// request, copying the instruction so nothing is edited in place. Every model
// call builds its request fresh, so the addition lives on that call alone: it
// never reaches the events the session stores, and the next turn is built
// without it.
func appendNudge(req *model.LLMRequest) {
	if req == nil {
		return
	}
	if req.Config == nil {
		req.Config = &genai.GenerateContentConfig{}
	}
	if req.Config.SystemInstruction == nil {
		req.Config.SystemInstruction = genai.NewContentFromText(lastStepNudge, genai.RoleUser)
		return
	}
	instruction := req.Config.SystemInstruction
	parts := make([]*genai.Part, 0, len(instruction.Parts)+1)
	parts = append(parts, instruction.Parts...)
	parts = append(parts, genai.NewPartFromText(lastStepNudge))
	req.Config.SystemInstruction = &genai.Content{Role: instruction.Role, Parts: parts}
}

// App returns the name the sessions are grouped under.
func (h *Harness) App() string {
	return h.app
}

// Run sends the prompt as the user's turn and returns the agent's final text.
// userID and sessionID identify the conversation; the session is created when
// it does not exist yet.
func (h *Harness) Run(ctx context.Context, userID, sessionID, prompt string) (string, error) {
	if userID == "" || sessionID == "" {
		return "", errors.New("agent: userID and sessionID are required")
	}
	var text strings.Builder
	for event, err := range h.RunEvents(ctx, userID, sessionID, prompt) {
		if err != nil {
			return "", err
		}
		if event == nil || event.Content == nil || !event.IsFinalResponse() {
			continue
		}
		for _, part := range event.Content.Parts {
			if part != nil {
				text.WriteString(part.Text)
			}
		}
	}
	return text.String(), nil
}

// RunEvents is Run without the filtering: it yields every event of the turn, so
// a caller can stream the answer or watch the tool calls.
//
// When the caller stops the turn — by cancelling ctx, as the stop endpoint
// does, or when the request goes away or times out — the conversation can end
// between the model asking for a tool and the tool answering. Before returning,
// the harness closes off every call the turn left unanswered, so the stored
// history keeps each tool call paired with a response (see closeInterrupted).
func (h *Harness) RunEvents(ctx context.Context, userID, sessionID, prompt string) iter.Seq2[*session.Event, error] {
	return func(yield func(*session.Event, error) bool) {
		if userID == "" || sessionID == "" {
			yield(nil, errors.New("agent: userID and sessionID are required"))
			return
		}
		message := genai.NewContentFromText(prompt, genai.RoleUser)

		// The invocation id keys the step counter; drop it when the turn ends,
		// so the counter never grows. A cancelled or timed-out turn left the
		// conversation open; close it off with a context that outlives the
		// cancellation, so the write still lands.
		var invocationID string
		defer func() {
			h.steps.forget(invocationID)
			if ctx.Err() != nil {
				h.closeInterrupted(context.WithoutCancel(ctx), userID, sessionID, invocationID)
			}
		}()
		for event, err := range h.runner.Run(ctx, userID, sessionID, message, adkagent.RunConfig{}) {
			if event != nil && invocationID == "" {
				invocationID = event.InvocationID
			}
			if !yield(event, err) {
				return
			}
		}
	}
}

// interruptedToolResult is what a tool call that never ran reports back: the
// turn was stopped before the call could run. It keeps the call from danging.
const interruptedToolResult = "the user interrupted the turn before this tool ran"

// closeInterrupted writes a synthetic function response for every tool call a
// stopped turn left unanswered. An unanswered call would make a model endpoint
// reject the next request and would show in the transcript as a call that never
// came back; the response closes both. A conversation the store does not know,
// or one with nothing left open, is left alone.
func (h *Harness) closeInterrupted(ctx context.Context, userID, sessionID, invocationID string) {
	conversation, err := h.load(ctx, userID, sessionID)
	if err != nil {
		return
	}
	pending := unansweredCalls(conversation)
	if len(pending) == 0 {
		return
	}
	parts := make([]*genai.Part, 0, len(pending))
	for _, call := range pending {
		parts = append(parts, &genai.Part{FunctionResponse: &genai.FunctionResponse{
			ID:       call.id,
			Name:     call.name,
			Response: map[string]any{"error": interruptedToolResult},
		}})
	}
	event := session.NewEventWithContext(ctx, invocationID)
	event.Author = h.agentName
	event.LLMResponse = model.LLMResponse{
		Content: &genai.Content{Role: genai.RoleUser, Parts: parts},
	}
	_ = h.sessions.AppendEvent(ctx, conversation, event)
}

// callRef names a function call so an unanswered one can be answered.
type callRef struct {
	id   string
	name string
}

// unansweredCalls returns the function calls of a conversation that no function
// response answers, in the order they were made.
func unansweredCalls(conversation session.Session) []callRef {
	answered := map[string]bool{}
	var calls []callRef
	for event := range conversation.Events().All() {
		if event == nil || event.Content == nil {
			continue
		}
		for _, part := range event.Content.Parts {
			if part == nil {
				continue
			}
			if part.FunctionCall != nil {
				calls = append(calls, callRef{id: part.FunctionCall.ID, name: part.FunctionCall.Name})
			}
			if part.FunctionResponse != nil {
				answered[part.FunctionResponse.ID] = true
			}
		}
	}
	pending := make([]callRef, 0, len(calls))
	for _, call := range calls {
		if !answered[call.id] {
			pending = append(pending, call)
		}
	}
	return pending
}

// Message is one entry of a conversation as it is shown to a user.
//
// A turn of text carries the role ("user" or "assistant"), its text, and the id
// of the event it came from; the event id anchors a fork and a point in time.
// A tool call and its result are entries of their own: they carry a Kind
// ("tool_call" or "tool_result"), the Tool name and, for a call, its arguments,
// for a result, its response — both JSON, capped.
type Message struct {
	EventID string `json:"event_id"`
	Role    string `json:"role"`
	Text    string `json:"text"`
	// Kind marks a non-text entry: "tool_call" or "tool_result". Empty is a
	// turn of text.
	Kind string `json:"kind,omitempty"`
	// Tool is the name of the tool a call or a result belongs to.
	Tool string `json:"tool,omitempty"`
	// Arguments is the JSON of the arguments of a tool call, capped.
	Arguments string `json:"arguments,omitempty"`
	// Response is the JSON of the result of a tool call, capped.
	Response  string    `json:"response,omitempty"`
	Timestamp time.Time `json:"timestamp"`
}

// SessionSummary describes a conversation for a picker.
type SessionSummary struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Folder    string    `json:"folder,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
	Messages  int       `json:"messages"`
}

// SessionCatalog is the optional part of a session store that carries a title
// and a folder per conversation and lists them cheaply. The Mongo store
// implements it; the harness falls back to List and Get when a store does
// not, and keeps the names and the folders it is given in-process (see
// metaStore).
type SessionCatalog interface {
	Summaries(ctx context.Context, appName, userID string) ([]SessionSummary, error)
	SetTitle(ctx context.Context, appName, userID, sessionID, title string) error
	SetFolder(ctx context.Context, appName, userID, sessionID, folder string) error
}

// History returns every turn of a conversation, in order, so a client can
// restore the transcript it shows.
func (h *Harness) History(ctx context.Context, userID, sessionID string) ([]Message, error) {
	return h.Timeline(ctx, userID, sessionID, "")
}

// Timeline returns the turns of a conversation up to a point: with an event id
// it stops after the turn that event belongs to, so a client can show the
// thread as it stood earlier. An empty event id returns every turn. The tool
// calls and the intermediate events are left out — only the prompts and the
// answers carry text.
func (h *Harness) Timeline(ctx context.Context, userID, sessionID, until string) ([]Message, error) {
	conversation, err := h.load(ctx, userID, sessionID)
	if err != nil {
		return nil, err
	}

	events := conversation.Events()
	cut := events.Len()
	if until != "" {
		for i := range events.Len() {
			if event := events.At(i); event != nil && event.ID == until {
				cut = i + 1
				break
			}
		}
	}

	messages := make([]Message, 0)
	for i := range cut {
		if message, ok := messageOf(events.At(i)); ok {
			messages = append(messages, message)
		}
	}
	return messages, nil
}

// Transcript returns every entry of a conversation up to a point, the tool
// calls and their results included, in order. Unlike Timeline, which returns
// the prompts and the answers alone, it keeps the steps between them, so a
// reader sees what the agent did. An empty event id returns every entry.
func (h *Harness) Transcript(ctx context.Context, userID, sessionID, until string) ([]Message, error) {
	conversation, err := h.load(ctx, userID, sessionID)
	if err != nil {
		return nil, err
	}

	events := conversation.Events()
	cut := events.Len()
	if until != "" {
		for i := range events.Len() {
			if event := events.At(i); event != nil && event.ID == until {
				cut = i + 1
				break
			}
		}
	}

	entries := make([]Message, 0)
	for i := range cut {
		entries = append(entries, entriesOf(events.At(i))...)
	}
	return entries, nil
}

// Sessions returns the conversations of a user, the most recent first.
func (h *Harness) Sessions(ctx context.Context, userID string) ([]SessionSummary, error) {
	if catalog, ok := h.sessions.(SessionCatalog); ok {
		return catalog.Summaries(ctx, h.app, userID)
	}

	list, err := h.sessions.List(ctx, &session.ListRequest{AppName: h.app, UserID: userID})
	if err != nil {
		return nil, err
	}
	summaries := make([]SessionSummary, 0, len(list.Sessions))
	for _, listed := range list.Sessions {
		full, err := h.sessions.Get(ctx, &session.GetRequest{AppName: h.app, UserID: userID, SessionID: listed.ID()})
		if err != nil {
			continue
		}
		summaries = append(summaries, summaryOf(full.Session))
	}
	// A store without names and folders keeps them in the harness; they stand
	// in place of the title derived from the first turn, and they place the
	// conversation in the folder hierarchy.
	for i := range summaries {
		meta := h.metas.get(userID, summaries[i].ID)
		if meta.Title != "" {
			summaries[i].Title = meta.Title
		}
		if meta.Folder != "" {
			summaries[i].Folder = meta.Folder
		}
	}
	sort.SliceStable(summaries, func(i, j int) bool {
		return summaries[i].UpdatedAt.After(summaries[j].UpdatedAt)
	})
	return summaries, nil
}

// Rename sets the name of a conversation. A store that carries names keeps
// the name itself; one that carries none — the in-memory store — keeps it in
// the harness, for as long as the harness lives, like the conversations
// themselves. The conversation has to exist: a name for nothing is a mistake
// worth reporting, not a silent no-op.
func (h *Harness) Rename(ctx context.Context, userID, sessionID, title string) error {
	if userID == "" || sessionID == "" {
		return errors.New("agent: userID and sessionID are required")
	}
	title = strings.TrimSpace(title)
	if title == "" {
		return errors.New("agent: a title is required")
	}
	if _, err := h.load(ctx, userID, sessionID); err != nil {
		return err
	}
	catalog, ok := h.sessions.(SessionCatalog)
	if !ok {
		h.metas.setTitle(userID, sessionID, title)
		return nil
	}
	return catalog.SetTitle(ctx, h.app, userID, sessionID, title)
}

// Move places a conversation in the folder hierarchy: the path names the
// folder, the empty path the root. Folders are implicit — a path exists while
// a conversation sits in it, and vanishes with the last one. The path follows
// NormalizeFolder; the conversation has to exist, like for a rename.
func (h *Harness) Move(ctx context.Context, userID, sessionID, folder string) error {
	if userID == "" || sessionID == "" {
		return errors.New("agent: userID and sessionID are required")
	}
	folder, err := NormalizeFolder(folder)
	if err != nil {
		return err
	}
	if _, err := h.load(ctx, userID, sessionID); err != nil {
		return err
	}
	catalog, ok := h.sessions.(SessionCatalog)
	if !ok {
		h.metas.setFolder(userID, sessionID, folder)
		return nil
	}
	return catalog.SetFolder(ctx, h.app, userID, sessionID, folder)
}

// Delete removes a conversation.
func (h *Harness) Delete(ctx context.Context, userID, sessionID string) error {
	if userID == "" || sessionID == "" {
		return errors.New("agent: userID and sessionID are required")
	}
	h.metas.forget(userID, sessionID)
	return h.sessions.Delete(ctx, &session.DeleteRequest{AppName: h.app, UserID: userID, SessionID: sessionID})
}

// NormalizeFolder cleans a session folder path: the spaces around the path
// and its segments are trimmed, and the empty path — the root — is valid. It
// rejects everything that is not a plain hierarchy: absolute paths, dot
// segments and empty segments. Clients validate with it and the harness
// normalizes with it, so both speak the same paths.
func NormalizeFolder(folder string) (string, error) {
	folder = strings.TrimSpace(folder)
	if folder == "" {
		return "", nil
	}
	segments := strings.Split(folder, "/")
	clean := make([]string, 0, len(segments))
	for _, segment := range segments {
		segment = strings.TrimSpace(segment)
		if segment == "" || segment == "." || segment == ".." {
			return "", fmt.Errorf("agent: %q is not a valid folder path", folder)
		}
		clean = append(clean, segment)
	}
	return strings.Join(clean, "/"), nil
}

// sessionMeta is what a store without names and folders carries itself: the
// name and the folder of one conversation.
type sessionMeta struct {
	Title  string
	Folder string
}

// metaStore keeps the names and the folders of conversations a session store
// cannot carry them itself — the in-memory one — for as long as the harness
// lives. It is keyed by user and session, like the conversations are.
type metaStore struct {
	mu    sync.Mutex
	metas map[string]sessionMeta
}

func newMetaStore() *metaStore {
	return &metaStore{metas: map[string]sessionMeta{}}
}

func metaKey(userID, sessionID string) string {
	return userID + "\x00" + sessionID
}

func (s *metaStore) get(userID, sessionID string) sessionMeta {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.metas[metaKey(userID, sessionID)]
}

func (s *metaStore) setTitle(userID, sessionID, title string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := metaKey(userID, sessionID)
	meta := s.metas[key]
	meta.Title = title
	s.metas[key] = meta
}

func (s *metaStore) setFolder(userID, sessionID, folder string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := metaKey(userID, sessionID)
	meta := s.metas[key]
	meta.Folder = folder
	s.metas[key] = meta
}

func (s *metaStore) forget(userID, sessionID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.metas, metaKey(userID, sessionID))
}

// Fork copies a conversation up to a point into a new one and returns its id.
// The source is left untouched, so continuing happens in the copy — a branch.
// An empty event id copies the whole conversation.
func (h *Harness) Fork(ctx context.Context, userID, sessionID, at string) (string, error) {
	source, err := h.load(ctx, userID, sessionID)
	if err != nil {
		return "", err
	}

	events := source.Events()
	keep := events.Len()
	if at != "" {
		for i := range events.Len() {
			if event := events.At(i); event != nil && event.ID == at {
				keep = i + 1
				break
			}
		}
	}

	forkID := platform.NewUUID(ctx)
	created, err := h.sessions.Create(ctx, &session.CreateRequest{
		AppName:   h.app,
		UserID:    userID,
		SessionID: forkID,
	})
	if err != nil {
		return "", err
	}
	for i := range keep {
		if err := h.sessions.AppendEvent(ctx, created.Session, events.At(i)); err != nil {
			return "", err
		}
	}
	return forkID, nil
}

// load reads a conversation.
func (h *Harness) load(ctx context.Context, userID, sessionID string) (session.Session, error) {
	if userID == "" || sessionID == "" {
		return nil, errors.New("agent: userID and sessionID are required")
	}
	response, err := h.sessions.Get(ctx, &session.GetRequest{
		AppName:   h.app,
		UserID:    userID,
		SessionID: sessionID,
	})
	if err != nil {
		return nil, err
	}
	return response.Session, nil
}

// messageOf maps one event to a turn, when it carries text.
func messageOf(event *session.Event) (Message, bool) {
	if event == nil || event.Content == nil || event.Partial {
		return Message{}, false
	}
	text := textOf(event.Content)
	if text == "" {
		return Message{}, false
	}
	role := "assistant"
	if event.Content.Role == "user" {
		role = "user"
	}
	return Message{EventID: event.ID, Role: role, Text: text, Timestamp: event.Timestamp}, true
}

// entriesOf maps one event to the entries it carries: the text of the turn (a
// prompt or an answer) and each tool call and result. An event that asks for a
// tool and answers in text yields both.
func entriesOf(event *session.Event) []Message {
	if event == nil || event.Content == nil || event.Partial {
		return nil
	}
	role := "assistant"
	if event.Content.Role == "user" {
		role = "user"
	}

	entries := make([]Message, 0, len(event.Content.Parts)+1)
	if text := textOf(event.Content); text != "" {
		entries = append(entries, Message{EventID: event.ID, Role: role, Text: text, Timestamp: event.Timestamp})
	}
	for _, part := range event.Content.Parts {
		if part == nil {
			continue
		}
		if part.FunctionCall != nil {
			entries = append(entries, Message{
				EventID:   event.ID,
				Role:      role,
				Kind:      "tool_call",
				Tool:      part.FunctionCall.Name,
				Arguments: payloadOf(part.FunctionCall.Args),
				Timestamp: event.Timestamp,
			})
		}
		if part.FunctionResponse != nil {
			entries = append(entries, Message{
				EventID:   event.ID,
				Role:      "tool",
				Kind:      "tool_result",
				Tool:      part.FunctionResponse.Name,
				Response:  payloadOf(part.FunctionResponse.Response),
				Timestamp: event.Timestamp,
			})
		}
	}
	return entries
}

// maxPayloadRunes caps the arguments of a call and the response of a result, so
// a large payload — an OCR text, a listing — does not swell the transcript.
const maxPayloadRunes = 4000

// payloadOf renders a tool argument or result as JSON, capped.
func payloadOf(value any) string {
	if value == nil {
		return ""
	}
	data, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	runes := []rune(string(data))
	if len(runes) > maxPayloadRunes {
		return string(runes[:maxPayloadRunes]) + " … (truncated)"
	}
	return string(runes)
}

// summaryOf builds the summary of a conversation: its title is its first user
// turn, and the count is the turns a client shows.
func summaryOf(conversation session.Session) SessionSummary {
	summary := SessionSummary{ID: conversation.ID(), UpdatedAt: conversation.LastUpdateTime()}
	for event := range conversation.Events().All() {
		message, ok := messageOf(event)
		if !ok {
			continue
		}
		summary.Messages++
		if summary.Title == "" && message.Role == "user" {
			summary.Title = firstLine(message.Text, 80)
		}
	}
	return summary
}

// firstLine returns the first line of a text, cut to a maximum length.
func firstLine(text string, max int) string {
	line := strings.TrimSpace(text)
	if index := strings.IndexByte(line, '\n'); index >= 0 {
		line = line[:index]
	}
	runes := []rune(line)
	if len(runes) > max {
		return strings.TrimSpace(string(runes[:max])) + "…"
	}
	return line
}

// GeminiModel builds the Google Gemini model from an API key, so a caller does
// not have to import the model package itself.
func GeminiModel(ctx context.Context, name, apiKey string) (model.LLM, error) {
	return gemini.NewModel(ctx, name, &genai.ClientConfig{APIKey: apiKey})
}

// MCPToolset connects to an MCP server over Streamable HTTP and exposes its
// tools to the agent — for example the sales assistant's MCP endpoint, so the
// agent can list enquiries and read master data while it reasons.
func MCPToolset(name, version, endpoint string) (tool.Toolset, error) {
	return MCPToolsetWithHeaders(name, version, endpoint, nil)
}

// MCPToolsetWithHeaders is MCPToolset with headers sent on every request to the
// server, for example an "X-Token" the endpoint requires to bypass a session
// check.
func MCPToolsetWithHeaders(name, version, endpoint string, headers http.Header) (tool.Toolset, error) {
	if endpoint == "" {
		return nil, errors.New("agent: mcp endpoint is required")
	}
	if name == "" {
		name = "blueprint-agent"
	}
	client := mcp.NewClient(&mcp.Implementation{Name: name, Version: version}, nil)
	transport := &mcp.StreamableClientTransport{Endpoint: endpoint}
	if len(headers) > 0 {
		transport.HTTPClient = &http.Client{
			Transport: headerTransport{base: http.DefaultTransport, headers: headers},
		}
	}
	return mcptoolset.New(mcptoolset.Config{
		Client:    client,
		Transport: transport,
	})
}

// headerTransport adds fixed headers to every request.
type headerTransport struct {
	base    http.RoundTripper
	headers http.Header
}

func (t headerTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	for key, values := range t.headers {
		for _, value := range values {
			request.Header.Add(key, value)
		}
	}
	return t.base.RoundTrip(request)
}
