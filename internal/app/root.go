// Package app wires the magma service: the configuration, the serve command
// that runs the harness behind the HTTP API, and the seed command that
// populates a workspace with sample data.
package app

import (
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/averios-gmbh/magma/internal/api/rest"
	"github.com/averios-gmbh/magma/internal/auth"
	"github.com/averios-gmbh/magma/internal/cli"
	"github.com/averios-gmbh/magma/internal/log"
	"github.com/averios-gmbh/magma/internal/sandbox"
	"github.com/averios-gmbh/magma/internal/tools"
	"github.com/averios-gmbh/magma/internal/webserver"
	"github.com/averios-gmbh/magma/internal/webui"
	"github.com/gin-gonic/gin"
	"github.com/go-viper/mapstructure/v2"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

// Configuration is the whole configuration of the service. The topics are
// grouped as the service is structured: the web server, the agent, the code
// tools, the workspace file endpoints, the session store and the optional
// auth.
type Configuration struct {
	// LogLevel is the logging level: debug, info, warn or error.
	LogLevel string `mapstructure:"log_level"`
	// Web configures the HTTP server.
	Web webserver.WebserverConfig `mapstructure:"web"`
	// Agent configures the model, the instruction and the turn bounds.
	Agent AgentConfig `mapstructure:"agent"`
	// Tools configures the code-execution bounds.
	Tools tools.Config `mapstructure:"tools"`
	// Sandbox configures the Landlock jail the tool commands run under.
	Sandbox sandbox.Config `mapstructure:"sandbox"`
	// Files configures the workspace file endpoints.
	Files rest.FilesConfig `mapstructure:"files"`
	// Sessions configures where conversations are stored.
	Sessions SessionsConfig `mapstructure:"sessions"`
	// Auth configures the optional bearer token.
	Auth AuthConfig `mapstructure:"auth"`
}

// AuthConfig is the configuration of the API auth.
type AuthConfig struct {
	// Provider selects the auth mode: "open" (the local-use default — no
	// credential), "bearer" (a static token on every call) or "kratos" (a
	// browser session cookie validated against a Kratos server, whose
	// identity is the acting user). Empty derives the provider from the
	// token: a set token is the bearer mode, an empty one the open mode —
	// the backward-compatible reading of the old auth.token.
	Provider string `mapstructure:"provider"`
	// Token, when set, is required as a bearer token on every /api/v1
	// request — the bearer mode. Empty leaves the API open, which suits a
	// local run. It belongs to the bearer provider; the open and kratos
	// providers refuse a config that sets it beside them.
	Token string `mapstructure:"token"`
	// Kratos configures the kratos provider.
	Kratos KratosConfig `mapstructure:"kratos"`
}

// KratosConfig configures the kratos auth provider.
type KratosConfig struct {
	// URL is the Kratos public API base the session cookie is validated
	// against, e.g. http://kratos:4433/. Required for the kratos provider.
	URL string `mapstructure:"url"`
	// LoginURL is the deployment's login page — where the chat UI sends an
	// unauthenticated browser. Empty leaves the raw Kratos flow endpoint as
	// the destination.
	LoginURL string `mapstructure:"login_url"`
}

// RootCmd is the cli root command; the service hangs its subcommands off
// it. The cli prints the banner and reads the config file before RunE.
var RootCmd = cli.RootCmd

// ServeCmd runs the agent behind the HTTP API until the process is signalled.
var ServeCmd = &cobra.Command{
	Use:   "serve",
	Short: "Run the magma agent and its HTTP API",
	Long: "Runs the agent harness with the shell and Python tools behind a small " +
		"HTTP API: a chat turn, a streaming turn, and the conversation listing " +
		"and transcript.",
	RunE: func(cmd *cobra.Command, args []string) error {
		ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
		defer stop()

		var cfg Configuration
		if err := decodeConfiguration(&cfg); err != nil {
			return err
		}
		applyEnvOverrides(&cfg)
		log.SetLogging(cfg.LogLevel)

		if !cfg.Agent.enabled() {
			log.Warn("magma: no agent model is configured; the chat endpoints " +
				"will fail until agent.model and agent.base_url are set")
		}

		// The auth provider decides who a request acts as: open for the
		// local run, the bearer token when one is configured, or the Kratos
		// session cookie. It is built before the service starts, so an
		// invalid auth config fails fast rather than serving turns.
		provider, err := auth.Build(cfg.Auth.Provider, cfg.Auth.Token,
			cfg.Auth.Kratos.URL, cfg.Auth.Kratos.LoginURL)
		if err != nil {
			return err
		}

		// The workspace is shared by the agent's code tools and the file
		// endpoints, so an uploaded file lands where the agent works.
		toolCfg := cfg.Tools.WithDefaults()
		// The jail config lives in its own top-level block and is assigned
		// into the tools config here: the tools block itself never carries
		// it, so a config file cannot nest it two ways.
		toolCfg.Sandbox = cfg.Sandbox.WithDefaults()
		workspace, err := tools.NewWorkspace(toolCfg.WorkspaceRoot)
		if err != nil {
			return err
		}

		// The backend decides where the tool commands run: as children of
		// this process (the default, and what the dev instances run), or on
		// the executor pods the mapping assigns users to. The pod backend
		// fails fast on a missing or invalid mapping.
		backend, err := buildBackend(toolCfg)
		if err != nil {
			return err
		}

		// The stores decide what survives a restart: the session store
		// keeps the conversations, the metadata store keeps the access
		// grants of the workspace files. An empty mongo_uri keeps the
		// sessions in memory and the workspaces owner-only.
		sessions, fileMeta, closeStores, err := buildStores(ctx, cfg.Sessions, cfg.Files.MetaCollection)
		if err != nil {
			return err
		}
		defer closeStores()

		harness, err := buildAgent(ctx, cfg.Agent, toolCfg, workspace, sessions, backend)
		if err != nil {
			return err
		}

		// The API group runs behind the auth provider: open for the local
		// run, the bearer token when one is configured, or the Kratos
		// session cookie.
		webServer := webserver.New().WithConfig(cfg.Web).WithContext(ctx)
		webServer.SetGinServer()
		apiGroup := webServer.GetAPIGroup()
		apiGroup.Use(gin.Recovery())
		apiGroup.Use(provider.Middleware())
		if cfg.LogLevel == "debug" || cfg.LogLevel == "trace" {
			apiGroup.Use(gin.Logger())
		}
		// The data-token store is shared: the mint endpoint runs in the
		// authed group, the view and data endpoints the sandboxed document
		// tabs call sit outside it.
		dataTokens := rest.NewDataTokens()
		rest.RegisterChat(apiGroup, harness, time.Duration(cfg.Agent.TurnTimeoutS)*time.Second)
		rest.RegisterFiles(apiGroup, workspace, cfg.Files, fileMeta)
		rest.RegisterFolders(apiGroup, workspace, fileMeta)
		rest.RegisterShares(apiGroup, workspace, fileMeta)
		rest.RegisterDataTokens(apiGroup, dataTokens)
		// The auth-config and the view and data endpoints sit outside the
		// auth group: a tab opened with window.open cannot send an
		// Authorization header, and the sandboxed documents pass their
		// credential as a query parameter, so they check it themselves
		// (header first, then token parameter). See rest.RegisterAuthConfig,
		// rest.RegisterFilesView and rest.RegisterData.
		apiRoot := webServer.GetRouter().Group(cfg.Web.ApiPrefix)
		rest.RegisterAuthConfig(apiRoot, provider)
		// The kratos provider adds the signed-in identity endpoint and the
		// same-origin logout fallback, and the view endpoint gains the
		// session cookie as a credential; behind sign-in the view and data
		// endpoints no longer fall open for tokenless callers.
		signedIn := provider.Name() == auth.ProviderKratos
		var sessionUser func(*gin.Context) (string, bool)
		if kratos, ok := provider.(*auth.Kratos); ok {
			rest.RegisterMe(apiGroup)
			rest.RegisterLogoutProxy(apiRoot, kratos)
			sessionUser = kratos.SessionUser
		}
		rest.RegisterFilesView(apiRoot, workspace, cfg.Auth.Token, dataTokens, fileMeta, signedIn, sessionUser)
		rest.RegisterData(apiRoot, workspace, cfg.Files, cfg.Auth.Token, dataTokens, fileMeta, signedIn)

		// Serve the built-in chat UI at the root so the service can be tested
		// from a browser. It sits outside the api group, so the page itself is
		// not behind the bearer token; the API calls it makes are. The vendor
		// route carries the third-party bundles the page lazy-loads for Office
		// previews — public for the same reason the page is.
		webServer.GetRouter().GET("/", webui.Handler())
		webServer.GetRouter().GET("/vendor/:file", webui.VendorHandler())
		webServer.GetRouter().GET("/assets/:file", webui.AssetsHandler())

		errChan := make(chan error, 1)
		go func() {
			errChan <- webServer.ListenAndServe()
		}()

		log.Infof("magma listening on %s:%d (provider=%s model=%s workspace=%s backend=%s)",
			cfg.Web.Address, cfg.Web.Port, cfg.Agent.Provider, cfg.Agent.Model, cfg.Tools.WorkspaceRoot, cfg.Tools.Backend)
		log.Infof("magma chat UI at http://localhost:%d/ (api under the web.api_prefix)", cfg.Web.Port)

		select {
		case err := <-errChan:
			if err != nil {
				return err
			}
			return nil
		case <-ctx.Done():
			log.Info("magma shutting down")
		}

		_ = webServer.Close()
		return nil
	},
}

func init() {
	cli.RootCmd.AddCommand(ServeCmd)
	cli.RootCmd.AddCommand(SeedCmd)
}

// decodeConfiguration decodes the config file into the struct, using the
// decode hooks below: durations, comma-separated slices and RFC 3339 times.
//
// It decodes from a fresh viper instance instead of the global one. The cli
// turns on viper.AutomaticEnv(), and with AutomaticEnv enabled viper's
// Unmarshal silently drops nested keys (agent.*, tools.*, web.*), leaving
// them zero while top-level keys still decode. A fresh instance reads the
// same file without AutomaticEnv, so the nested blocks decode correctly.
// Environment overrides for those keys are applied explicitly afterwards by
// applyEnvOverrides.
func decodeConfiguration(cfg *Configuration) error {
	v := viper.New()
	configFile := viper.ConfigFileUsed()
	if configFile == "" {
		configFile = "./config.yaml"
	}
	v.SetConfigFile(configFile)
	if err := v.ReadInConfig(); err != nil {
		return fmt.Errorf("decode config %s: %w", configFile, err)
	}
	return v.Unmarshal(cfg, func(dc *mapstructure.DecoderConfig) {
		dc.DecodeHook = mapstructure.ComposeDecodeHookFunc(
			mapstructure.StringToTimeDurationHookFunc(),
			mapstructure.StringToSliceHookFunc(","),
			mapstructure.StringToTimeHookFunc(time.RFC3339),
		)
	})
}

// applyEnvOverrides lets a container repoint the service without a mounted
// config. It is applied to the decoded struct directly, because the global
// viper's AutomaticEnv handling does not reliably reach nested keys.
func applyEnvOverrides(cfg *Configuration) {
	setString := func(target *string, env string) {
		if v, ok := os.LookupEnv(env); ok && v != "" {
			*target = v
		}
	}
	setInt := func(target *int, env string) {
		if v, ok := envInt(env); ok {
			*target = v
		}
	}
	setInt64 := func(target *int64, env string) {
		if v, ok := envInt64(env); ok {
			*target = v
		}
	}
	// setHeaders reads a comma-separated list of key=value pairs, so an
	// endpoint that wants a header on every call — OpenCode Go's
	// x-opencode-session, say — can be pointed at without a config edit.
	setHeaders := func(target *map[string]string, env string) {
		v, ok := os.LookupEnv(env)
		if !ok || strings.TrimSpace(v) == "" {
			return
		}
		headers := map[string]string{}
		for _, pair := range strings.Split(v, ",") {
			key, value, found := strings.Cut(pair, "=")
			key = strings.TrimSpace(key)
			if !found || key == "" {
				continue
			}
			headers[key] = strings.TrimSpace(value)
		}
		if len(headers) > 0 {
			*target = headers
		}
	}

	// Top-level. The fresh-viper decode reads these from the file only, so
	// the environment override is applied here (the banner reads app_name
	// from the global viper separately).
	setString(&cfg.LogLevel, "LOG_LEVEL")

	setString(&cfg.Agent.Provider, "AGENT_PROVIDER")
	setString(&cfg.Agent.Model, "AGENT_MODEL")
	setString(&cfg.Agent.BaseURL, "AGENT_BASE_URL")
	setString(&cfg.Agent.APIKey, "AGENT_API_KEY")
	setString(&cfg.Agent.APIKeyEnv, "AGENT_API_KEY_ENV")
	setHeaders(&cfg.Agent.Headers, "AGENT_HEADERS")
	setString(&cfg.Agent.Instruction, "AGENT_INSTRUCTION")
	setInt(&cfg.Agent.MaxSteps, "AGENT_MAX_STEPS")
	setInt(&cfg.Agent.MaxContextTokens, "AGENT_MAX_CONTEXT_TOKENS")
	setInt(&cfg.Agent.TurnTimeoutS, "AGENT_TURN_TIMEOUT_S")

	setString(&cfg.Tools.WorkspaceRoot, "TOOLS_WORKSPACE_ROOT")
	setInt(&cfg.Tools.TimeoutDefaultS, "TOOLS_TIMEOUT_DEFAULT_S")
	setInt(&cfg.Tools.TimeoutMaxS, "TOOLS_TIMEOUT_MAX_S")
	setInt(&cfg.Tools.MaxOutputBytes, "TOOLS_MAX_OUTPUT_BYTES")
	setString(&cfg.Tools.PythonBin, "TOOLS_PYTHON_BIN")
	setString(&cfg.Tools.ShellBin, "TOOLS_SHELL_BIN")
	setString(&cfg.Tools.Backend, "TOOLS_BACKEND")
	setString(&cfg.Tools.ExecutorMapping, "TOOLS_EXECUTOR_MAPPING")
	setString(&cfg.Tools.RunnerToken, "TOOLS_RUNNER_TOKEN")

	setString(&cfg.Sandbox.Mode, "SANDBOX_MODE")
	setString(&cfg.Sandbox.Net, "SANDBOX_NET")

	setInt64(&cfg.Files.MaxUploadBytes, "FILES_MAX_UPLOAD_BYTES")
	setInt64(&cfg.Files.MaxDataBytes, "FILES_MAX_DATA_BYTES")
	setString(&cfg.Files.MetaCollection, "FILES_META_COLLECTION")

	setString(&cfg.Sessions.MongoURI, "SESSIONS_MONGO_URI")
	setString(&cfg.Sessions.MongoDatabase, "SESSIONS_MONGO_DATABASE")
	setString(&cfg.Sessions.MongoCollection, "SESSIONS_MONGO_COLLECTION")

	setString(&cfg.Web.Address, "WEB_ADDRESS")
	setInt(&cfg.Web.Port, "WEB_PORT")
	setString(&cfg.Auth.Provider, "AUTH_PROVIDER")
	setString(&cfg.Auth.Token, "AUTH_TOKEN")
	setString(&cfg.Auth.Kratos.URL, "AUTH_KRATOS_URL")
	setString(&cfg.Auth.Kratos.LoginURL, "AUTH_KRATOS_LOGIN_URL")
}

// buildBackend constructs the tool backend from the configuration. The local
// backend runs commands as children of the service process; the pod backend
// routes them to the executor pods the mapping assigns users to. An unknown
// backend, or a pod backend whose mapping is missing or invalid, is an error
// the service refuses to start on.
func buildBackend(cfg tools.Config) (tools.Backend, error) {
	switch cfg.Backend {
	case tools.BackendLocal:
		return tools.LocalBackend{}, nil
	case tools.BackendPod:
		resolver, err := tools.NewResolver(cfg.ExecutorMapping)
		if err != nil {
			return nil, err
		}
		return tools.NewPodBackend(resolver, cfg.RunnerToken), nil
	default:
		return nil, fmt.Errorf("tools: unknown backend %q (want local or pod)", cfg.Backend)
	}
}

// envInt reads an environment variable as an integer, reporting whether it was
// set and parsed.
func envInt(env string) (int, bool) {
	value, ok := os.LookupEnv(env)
	if !ok || value == "" {
		return 0, false
	}
	n, err := strconv.Atoi(value)
	if err != nil {
		return 0, false
	}
	return n, true
}

// envInt64 reads an environment variable as a 64-bit integer, reporting
// whether it was set and parsed.
func envInt64(env string) (int64, bool) {
	value, ok := os.LookupEnv(env)
	if !ok || value == "" {
		return 0, false
	}
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}
