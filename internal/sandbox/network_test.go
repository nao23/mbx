package sandbox

import (
	"slices"
	"testing"

	"github.com/nao23/mbx/internal/config"
)

// The network config merges the user's with the features' hosts and rules in order, bypasses TLS only for
// hosts that needn't be intercepted, and leaves the config unmodified
func TestBuildNetwork(t *testing.T) {
	cfg := &config.Config{
		Microsandbox: map[string]any{
			"network": map[string]any{
				"policy": "none",
				"allow":  []any{"pypi.org", "github.com:tcp:443", "10.0.0.0/8"},
				"tls":    map[string]any{"bypass": []any{"preset.example.com"}},
			},
			"secrets": map[string]any{
				"MY_TOKEN": map[string]any{"allow": []any{"api.example.com"}},
			},
		},
		NetworkExtras: config.NetworkExtras{TLSIntercept: []string{"pypi.org"}},
	}
	net := buildNetwork(cfg,
		[]string{
			"api.anthropic.com",
			"platform.claude.com",
			"api.example.com", // already added as a secret destination
			"api.github.com:tcp:443",
			"codeload.github.com:tcp:443",
		},
		[]string{"140.82.112.0/20:tcp:22"},
		[]string{"api.anthropic.com", "api.github.com"},
	)

	// IP rules first, then the user's, the config's secret destinations, and the features' rules as given
	if got, want := net["allow"], []string{"140.82.112.0/20:tcp:22", "pypi.org", "github.com:tcp:443", "10.0.0.0/8",
		"api.example.com", "api.anthropic.com", "platform.claude.com", "api.github.com:tcp:443",
		"codeload.github.com:tcp:443"}; !slices.Equal(got.([]string), want) {
		t.Errorf("allow = %v, want %v", got, want)
	}
	if net["policy"] != "none" {
		t.Errorf("policy = %v, want the user's value kept", net["policy"])
	}
	tls := net["tls"].(map[string]any)
	if tls["enabled"] != true {
		t.Errorf("tls.enabled = %v, want true", tls["enabled"])
	}
	// Only domains that aren't intercepted (secret destinations, tls_intercept), and not rules by IP. A rule with
	// ports gives its bare domain
	if got, want := tls["bypass"], []string{"preset.example.com", "github.com", "platform.claude.com", "codeload.github.com"}; !slices.Equal(got.([]string), want) {
		t.Errorf("tls.bypass = %v, want %v", got, want)
	}

	// The config itself isn't modified
	orig := cfg.Microsandbox["network"].(map[string]any)
	if len(orig["allow"].([]any)) != 3 || len(orig["tls"].(map[string]any)) != 1 {
		t.Errorf("config was modified: %v", orig)
	}
}

// The user's tls.enabled: false is kept
func TestBuildNetworkKeepsTLSEnabled(t *testing.T) {
	cfg := &config.Config{Microsandbox: map[string]any{
		"network": map[string]any{"tls": map[string]any{"enabled": false}},
	}}
	if got := buildNetwork(cfg, nil, nil, nil)["tls"].(map[string]any)["enabled"]; got != false {
		t.Errorf("tls.enabled = %v, want the user's false kept", got)
	}
}
