package sandbox

import (
	"fmt"
	"net/netip"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/nao23/mbx/internal/config"
	"github.com/nao23/mbx/internal/mcpgateway"
	"github.com/nao23/mbx/internal/msb"
)

type plan struct {
	conf    map[string]any // --conf (microsandbox_config without network)
	net     map[string]any // --net-conf
	flags   []msb.Flag
	ipRules []string // in net, collapsed in dry-run output
}

// Single-valued flags mbx sets itself; microsandbox_flags can't override them
var reservedFlags = []string{"name", "conf", "net-conf", "workdir"}

// microsandboxFlags passes microsandbox_flags uninterpreted: a list repeats the flag,
// true is a bare flag, false or null omits it.
func microsandboxFlags(cfg *config.Config) ([]msb.Flag, error) {
	names := make([]string, 0, len(cfg.MicrosandboxFlags))
	for k := range cfg.MicrosandboxFlags {
		names = append(names, k)
	}
	sort.Strings(names)
	const note = "microsandbox_flags in the config"
	var flags []msb.Flag
	for _, k := range names {
		name := strings.TrimPrefix(k, "--")
		if slices.Contains(reservedFlags, name) {
			return nil, fmt.Errorf("microsandbox_flags: --%s is set by mbx and can't be overridden", name)
		}
		switch v := cfg.MicrosandboxFlags[k].(type) {
		case nil:
		case bool:
			if v {
				flags = append(flags, msb.Flag{Name: "--" + name, Note: note})
			}
		case []any:
			for _, it := range v {
				flags = append(flags, msb.Flag{Name: "--" + name, Value: fmt.Sprint(it), Note: note})
			}
		default:
			flags = append(flags, msb.Flag{Name: "--" + name, Value: fmt.Sprint(v), Note: note})
		}
	}
	return flags, nil
}

// buildPlan builds what's passed to msb create. repo is the host repository in clone mode, else "".
// gateway may be nil.
func buildPlan(cfg *config.Config, workspace, repo, name string, gateway *mcpgateway.Registration) plan {
	conf := map[string]any{}
	for k, v := range cfg.Microsandbox {
		if k != "network" {
			conf[k] = v
		}
	}
	features := features(cfg, workspace, repo, gateway)
	// The features' patches go after the user's own
	for _, f := range features {
		if len(f.Patches) > 0 {
			patches, _ := conf["patches"].([]any)
			conf["patches"] = append(append([]any{}, patches...), f.Patches...)
		}
	}

	// The workspace is at the host's path (mounted, or cloned in clone mode), so its session directory
	// (projects/<path>) matches the host's
	const labelNote = "Labels that mark it as mbx's, for mbx ls"
	flags := []msb.Flag{
		{Name: "--name", Value: name, Note: "Sandbox"},
		{Name: "--label", Value: labelMbx + "=1", Note: labelNote},
		{Name: "--label", Value: labelAgent + "=" + cfg.Agent, Note: labelNote},
		{Name: "--label", Value: labelWorkspace + "=" + workspace, Note: labelNote},
	}
	if repo != "" {
		flags = append(flags, msb.Flag{Name: "--label", Value: labelClone + "=1", Note: "Created in clone mode, kept on reconnect"})
	} else {
		flags = append(flags, msb.Flag{Name: "--volume", Value: workspace + ":" + workspace, Note: "Workspace (same path as on the host)"})
	}
	flags = append(flags, msb.Flag{Name: "--workdir", Value: workspace, Note: "Workspace (same path as on the host)"})
	extra, _ := microsandboxFlags(cfg) // checked by validate
	flags = append(flags, extra...)
	for _, f := range features {
		if s := f.Secret; s != nil {
			flags = append(flags, msb.Flag{
				Name:  "--secret",
				Value: s.Env + "@" + strings.Join(s.Hosts, ","),
				Note:  "Agent and feature tokens (the VM gets a placeholder; the real value is swapped in on send)",
			})
		}
	}
	for _, f := range features {
		flags = append(flags, f.Flags...)
	}
	for i, f := range flags {
		if f.Name == "--volume" {
			flags[i].Value = resolveVolumeSource(f.Value)
		}
	}

	var domains, ipRules, intercept []string
	for _, f := range features {
		if s := f.Secret; s != nil {
			intercept = append(intercept, s.Hosts...)
		}
		for _, rule := range f.Allow {
			if isIPRule(rule) {
				ipRules = append(ipRules, rule)
			} else {
				domains = append(domains, rule)
			}
		}
	}
	return plan{conf: conf, net: buildNetwork(cfg, domains, ipRules, intercept), flags: flags, ipRules: ipRules}
}

// resolveVolumeSource resolves symlinks in a --volume's host path (SRC:DST[:OPTS]), as msb refuses a bind
// mount whose host path goes through one (e.g. ~/.claude linked from a dotfiles repo). The VM path is kept,
// so the workspace stays at the host's path. A source not there yet (one Prepare creates, like
// ~/.claude/projects) gets its parent resolved. One that can't be resolved is left as is.
func resolveVolumeSource(v string) string {
	src, rest, ok := strings.Cut(v, ":")
	if !ok || !filepath.IsAbs(src) {
		return v
	}
	if resolved, err := filepath.EvalSymlinks(src); err == nil {
		return resolved + ":" + rest
	}
	if dir, err := filepath.EvalSymlinks(filepath.Dir(src)); err == nil {
		return filepath.Join(dir, filepath.Base(src)) + ":" + rest
	}
	return v
}

// isIPRule reports whether an allow rule is by IP (e.g. 140.82.112.0/20:tcp:22), not by domain
func isIPRule(rule string) bool {
	addr, _, _ := strings.Cut(rule, ":")
	_, prefixErr := netip.ParsePrefix(addr)
	_, addrErr := netip.ParseAddr(addr)
	return prefixErr == nil || addrErr == nil
}

// collapseRules shows the given allow rules (such as GitHub's 100+ SSH IP ranges) as a one-line count.
func collapseRules(yamlText string, rules []string) string {
	var out []string
	n, at := 0, -1
	for _, line := range strings.Split(yamlText, "\n") {
		if rule, ok := strings.CutPrefix(strings.TrimSpace(line), "- "); ok && slices.Contains(rules, rule) {
			if at < 0 {
				at = len(out)
				out = append(out, "")
			}
			n++
			continue
		}
		out = append(out, line)
	}
	if at >= 0 {
		out[at] = fmt.Sprintf("    # (%d IP rules from the features, placed before the domains)", n)
	}
	return strings.Join(out, "\n")
}
