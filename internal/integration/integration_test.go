package integration

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nao23/mbx/internal/config"
	"github.com/nao23/mbx/internal/testutil"
)

// Tests run no external commands: PATH is empty so any command fails instead of running
func TestMain(m *testing.M) {
	os.Setenv("PATH", "")
	os.Exit(m.Run())
}

func names(cfg *config.Config) []string {
	var out []string
	for _, in := range Enabled(cfg) {
		out = append(out, in.Name)
	}
	return out
}

// None by default. herdr-app turns on ssh, as it reaches sandboxes over ssh
func TestEnabled(t *testing.T) {
	for yamlText, want := range map[string][]string{
		"version: 1\n":                                                       nil,
		"integrations: {ssh: {enabled: true}}\n":                             {"ssh"},
		"integrations: {herdr-app: {enabled: true}}\n":                       {"ssh", "herdr-app"},
		"integrations: {ssh: {enabled: true}, herdr-app: {enabled: true}}\n": {"ssh", "herdr-app"},
	} {
		testutil.WriteConfig(t, yamlText)
		cfg, err := config.Load(t.TempDir(), "")
		if err != nil {
			t.Fatal(err)
		}
		if got := names(cfg); !slices.Equal(got, want) {
			t.Errorf("%s: Enabled = %v, want %v", yamlText, got, want)
		}
	}
}

// The ssh config reaches any sandbox through msb ssh serve,
// with mbx's own key and known_hosts (both in its state dir).
// The command line names the config and the sandbox, quoted
func TestSSHConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".local", "state", "mbx", "ssh")
	text := sshConfigText()
	for _, want := range []string{
		"ProxyCommand msb ssh serve --stdio %h\n",
		"IdentityFile " + filepath.Join(dir, "id_ed25519") + "\n",
		"IdentitiesOnly yes\n",
		"UserKnownHostsFile " + filepath.Join(dir, "known_hosts") + "\n",
		"StrictHostKeyChecking accept-new\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("ssh config lacks %q:\n%s", want, text)
		}
	}
	if got, want := SSHCommand("claude-my repo"), "ssh -F "+filepath.Join(dir, "config")+" 'claude-my repo'"; got != want {
		t.Errorf("SSHCommand = %q, want %q", got, want)
	}
}
