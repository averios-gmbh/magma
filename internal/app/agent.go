package app

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/averios-gmbh/magma/internal/log"
	"github.com/averios-gmbh/magma/internal/tools"
	agent "github.com/averios-gmbh/magma/pkg/agent"
	"google.golang.org/adk/model"
	"google.golang.org/adk/session"
	"google.golang.org/adk/tool"
)

// AgentConfig is the configuration of the agent the service runs. It names the
// model, the tools and the instruction that steer it.
type AgentConfig struct {
	// Provider is the model family: "openai" (any OpenAI-compatible endpoint)
	// or "gemini". Empty means openai.
	Provider string `mapstructure:"provider"`
	// Model is the model name the endpoint expects.
	Model string `mapstructure:"model"`
	// BaseURL is the API root of an OpenAI-compatible endpoint, e.g.
	// "http://localhost:8080/v1". Required for the openai provider.
	BaseURL string `mapstructure:"base_url"`
	// APIKey sets the key directly. Prefer APIKeyEnv.
	APIKey string `mapstructure:"api_key"`
	// APIKeyEnv names the environment variable the key is read from. Empty for
	// a local endpoint that needs no key.
	APIKeyEnv string `mapstructure:"api_key_env"`
	// Instruction is the system prompt. Empty uses the built-in one.
	Instruction string `mapstructure:"instruction"`
	// MaxSteps caps the model calls of one turn. Zero means the harness
	// default.
	MaxSteps int `mapstructure:"max_steps"`
	// MaxContextTokens is the token budget of the prompt sent to the model.
	// A conversation that outgrows it is trimmed before the call. Zero means
	// the harness default; a negative value disables the trimming.
	MaxContextTokens int `mapstructure:"max_context_tokens"`
	// TurnTimeoutS bounds one chat turn in seconds, even when a model call or
	// a tool hangs. Zero means 600.
	TurnTimeoutS int `mapstructure:"turn_timeout_s"`
	// MCPServers names remote MCP servers exposed to the agent as extra
	// toolsets. Empty runs the agent with the built-in code tools alone.
	MCPServers []MCPServerConfig `mapstructure:"mcp_servers"`
	// Headers adds a header to every model call. An endpoint may want one
	// for routing — OpenCode Go asks for x-opencode-session. Empty sends
	// none.
	Headers map[string]string `mapstructure:"headers"`
}

// MCPServerConfig is one remote MCP server the agent may read through.
type MCPServerConfig struct {
	// Name identifies the toolset to the model.
	Name string `mapstructure:"name"`
	// Endpoint is the Streamable HTTP endpoint of the server.
	Endpoint string `mapstructure:"endpoint"`
	// Version is the client version reported to the server. Optional.
	Version string `mapstructure:"version"`
	// Token is sent as X-Token on every request, when the server requires one.
	Token string `mapstructure:"token"`
}

// enabled reports whether the agent has a model to run on.
func (c AgentConfig) enabled() bool {
	return c.Model != ""
}

// apiKey resolves the provider key: the configured key first, then the
// environment variable it names.
func (c AgentConfig) apiKey() string {
	if c.APIKey != "" {
		return c.APIKey
	}
	if c.APIKeyEnv != "" {
		return os.Getenv(c.APIKeyEnv)
	}
	return ""
}

// buildModel builds the language model of the configured provider.
func buildModel(ctx context.Context, cfg AgentConfig) (model.LLM, error) {
	if cfg.Model == "" {
		return nil, fmt.Errorf("agent: no model is configured")
	}
	switch cfg.Provider {
	case "", "openai":
		if cfg.BaseURL == "" {
			return nil, fmt.Errorf("agent: base_url is required for the openai provider")
		}
		// Headers an endpoint wants on every call, e.g. OpenCode Go's
		// routing header.
		var headers http.Header
		for key, value := range cfg.Headers {
			if key == "" {
				continue
			}
			if headers == nil {
				headers = http.Header{}
			}
			headers.Set(key, value)
		}
		// The OpenAI adapter drops the usage field of the endpoint's
		// response; the transport hook and the decorator restore it, so turns
		// can be metered. The client keeps the adapter's default timeout.
		return trackUsage(agent.OpenAIModel(agent.OpenAIConfig{
			BaseURL: cfg.BaseURL,
			APIKey:  cfg.apiKey(),
			Model:   cfg.Model,
			Headers: headers,
			HTTPClient: &http.Client{
				Timeout:   60 * time.Second,
				Transport: usageTransport{},
			},
		})), nil
	case "gemini":
		return agent.GeminiModel(ctx, cfg.Model, cfg.apiKey())
	default:
		return nil, fmt.Errorf("agent: unknown provider %q", cfg.Provider)
	}
}

// buildToolsets builds the optional MCP toolsets from the configuration. A
// server that fails to connect is logged and skipped, so one unreachable
// server does not stop the agent from running with its code tools.
func buildToolsets(cfg AgentConfig) []tool.Toolset {
	var toolsets []tool.Toolset
	for _, server := range cfg.MCPServers {
		if server.Endpoint == "" {
			continue
		}
		var headers http.Header
		if server.Token != "" {
			headers = http.Header{}
			headers.Set("X-Token", server.Token)
		}
		toolset, err := agent.MCPToolsetWithHeaders(server.Name, server.Version, server.Endpoint, headers)
		if err != nil {
			log.Errorf(err, "the mcp toolset %q; the agent runs without it", server.Name)
			continue
		}
		toolsets = append(toolsets, toolset)
	}
	return toolsets
}

// buildAgent builds the harness the API runs. The code tools reach the shared
// per-session workspace, the same one the file endpoints serve; the sessions
// go to the given store, so a persistent store lets a conversation outlive
// the process — a nil store keeps them in memory, and a conversation then
// lives as long as the process. The backend decides where the tool commands
// run. The model is not called here — that happens on the first turn. The tool
// config is expected to have gone through WithDefaults.
func buildAgent(ctx context.Context, cfg AgentConfig, toolCfg tools.Config, workspace *tools.Workspace, sessions session.Service, backend tools.Backend) (*agent.Harness, error) {
	instance, err := buildModel(ctx, cfg)
	if err != nil {
		return nil, err
	}

	shellTool, err := tools.NewShellTool(toolCfg, workspace, backend)
	if err != nil {
		return nil, fmt.Errorf("agent: build the shell tool: %w", err)
	}
	pythonTool, err := tools.NewPythonTool(toolCfg, workspace, backend)
	if err != nil {
		return nil, fmt.Errorf("agent: build the python tool: %w", err)
	}

	instruction := cfg.Instruction
	if instruction == "" {
		instruction = DefaultInstruction
	}

	return agent.New(agent.Config{
		Name:             "magma",
		Description:      "A general-purpose agent that performs tasks by running shell commands and Python scripts in a workspace.",
		Instruction:      instruction,
		Model:            instance,
		Tools:            []tool.Tool{shellTool, pythonTool},
		Toolsets:         buildToolsets(cfg),
		AppName:          "magma",
		SessionService:   sessions,
		MaxSteps:         cfg.MaxSteps,
		MaxContextTokens: cfg.MaxContextTokens,
	})
}
