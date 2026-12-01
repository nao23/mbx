package sandbox

import (
	"slices"
	"strings"

	"github.com/nao23/mbx/internal/config"
)

// buildNetwork adds the features' allow rules (domains and ipRules) to microsandbox_config.network, and turns on
// TLS interception for the intercept domains (secret destinations, as secret substitution requires it). ipRules go
// first, as the first matching rule wins and IP rules skip microsandbox's wait on domain rules.
// It's a single config, as microsandbox replaces lists when layering configs.
func buildNetwork(cfg *config.Config, domains, ipRules, intercept []string) map[string]any {
	nm := map[string]any{}
	if n, ok := cfg.Microsandbox["network"].(map[string]any); ok {
		for k, v := range n {
			nm[k] = v
		}
	}

	allow := config.StringList(nm["allow"])
	intercept = config.AppendUnique(append([]string{}, cfg.NetworkExtras.TLSIntercept...), intercept...)
	// The config's own secrets: their destinations are allowed, and intercepted for substitution
	for _, s := range secretAllowHosts(cfg) {
		allow = config.AppendUnique(allow, s)
		intercept = config.AppendUnique(intercept, s)
	}
	allow = config.AppendUnique(allow, domains...)

	nm["allow"] = append(append([]string{}, ipRules...), allow...)

	// Not every client trusts microsandbox's CA (Java, containers that ignore the CA variables),
	// so intercept nothing else
	tls := map[string]any{}
	if t, ok := nm["tls"].(map[string]any); ok {
		for k, v := range t {
			tls[k] = v
		}
	}
	if _, ok := tls["enabled"]; !ok {
		tls["enabled"] = true
	}
	bypass := config.StringList(tls["bypass"])
	for _, rule := range allow {
		if d := ruleDomain(rule); d != "" && !slices.Contains(intercept, d) {
			bypass = config.AppendUnique(bypass, d)
		}
	}
	tls["bypass"] = bypass
	nm["tls"] = tls
	return nm
}

func secretAllowHosts(cfg *config.Config) []string {
	var hosts []string
	secrets, _ := cfg.Microsandbox["secrets"].(map[string]any)
	for _, v := range secrets {
		if s, ok := v.(map[string]any); ok {
			hosts = config.AppendUnique(hosts, config.StringList(s["allow"])...)
		}
	}
	return hosts
}

// ruleDomain returns an allow rule's domain (github.com:tcp:443 gives github.com), or "" for a rule by IP,
// as TLS settings take bare domains
func ruleDomain(rule string) string {
	if isIPRule(rule) {
		return ""
	}
	domain, _, _ := strings.Cut(rule, ":")
	return domain
}
