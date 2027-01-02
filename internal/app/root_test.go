package app

import "testing"

// TestApplyEnvOverridesAgentHeaders verifies that AGENT_HEADERS carries
// key=value pairs onto the agent config — the header an endpoint such as
// OpenCode Go asks for on every call — trimming the spaces around them and
// keeping an '=' inside a value.
func TestApplyEnvOverridesAgentHeaders(t *testing.T) {
	t.Setenv("AGENT_HEADERS", "x-opencode-session= magma-1 , x-other=a=b")
	var cfg Configuration
	applyEnvOverrides(&cfg)

	if got := cfg.Agent.Headers["x-opencode-session"]; got != "magma-1" {
		t.Errorf("x-opencode-session = %q, want magma-1", got)
	}
	if got := cfg.Agent.Headers["x-other"]; got != "a=b" {
		t.Errorf("x-other = %q, want a=b", got)
	}
}

// TestApplyEnvOverridesAgentHeadersEmpty verifies that an empty AGENT_HEADERS
// leaves the headers the config file set alone, rather than clearing them.
func TestApplyEnvOverridesAgentHeadersEmpty(t *testing.T) {
	t.Setenv("AGENT_HEADERS", "   ")
	cfg := Configuration{Agent: AgentConfig{Headers: map[string]string{"keep": "1"}}}
	applyEnvOverrides(&cfg)

	if got := cfg.Agent.Headers["keep"]; got != "1" {
		t.Errorf("headers = %v, want the file's headers left alone", cfg.Agent.Headers)
	}
}
