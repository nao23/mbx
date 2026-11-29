package mcpgateway

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/zalando/go-keyring"

	"github.com/nao23/mbx/internal/config"
	"github.com/nao23/mbx/internal/secret"
	"github.com/nao23/mbx/internal/ui"
)

// ClaudeAIPrefix marks a claude.ai connector among a registration's servers.
const ClaudeAIPrefix = "claudeai:"

// claudeAIConnector is a claude.ai connector, reached through Anthropic's MCP proxy with the host claude's
// claude.ai token. The tools blocked in its claude.ai settings are hidden and refused.
type claudeAIConnector struct {
	display string // the connector's display name, e.g. Slack
}

func (c claudeAIConnector) token() (string, time.Time, error) { return hostClaudeAIToken() }

func (c claudeAIConnector) target(token string) (string, toolPolicy, error) {
	id, policy, err := findConnector(token, c.display)
	if err != nil {
		return "", toolPolicy{}, err
	}
	log.Printf("%s%s: connector %s, blocked tools %v", ClaudeAIPrefix, c.display, id, policy.blockedNames())
	return "https://mcp-proxy.anthropic.com/v1/mcp/" + id, policy, nil
}

// prepare adds the client session ID Anthropic's MCP proxy requires; one per sandbox.
func (c claudeAIConnector) prepare(req *http.Request, reg *Registration) {
	req.Header.Set("X-Mcp-Client-Session-Id", reg.Session)
}

// ConnectorStatus shows whether the host claude's claude.ai token, which the connectors use, is valid.
func ConnectorStatus(connectors []string) {
	st := ui.For(os.Stdout)
	fmt.Println(st.Bold("claude.ai connectors") + "  " + st.Dim("claude.claude_ai_connectors · the host claude's token"))
	names := strings.Join(connectors, ", ")
	where := [2]string{"credentials", hostClaudeCredentialsPlace() + " (claudeAiOauth), the host claude's login"}
	if _, expires, err := hostClaudeAIToken(); err != nil {
		statusItem(st, false, names, err.Error(), where)
	} else {
		statusItem(st, true, names, "valid until "+expires.Local().Format(statusTimeLayout)+" · refreshed by using the host's claude", where)
	}
}

// findConnector returns the connector's ID and tool permissions.
func findConnector(token, display string) (string, toolPolicy, error) {
	req, _ := http.NewRequest(http.MethodGet, "https://api.anthropic.com/v1/mcp_servers?limit=1000", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("anthropic-beta", "mcp-servers-2025-12-04")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", toolPolicy{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 500))
		return "", toolPolicy{}, fmt.Errorf("list claude.ai connectors: %s: %s", resp.Status, body)
	}
	var list struct {
		Data []struct {
			ID                   string `json:"id"`
			DisplayName          string `json:"display_name"`
			DefaultMaxPermission string `json:"default_max_permission"`
			Tools                []struct {
				Name                   string `json:"name"`
				EffectiveMaxPermission string `json:"effective_max_permission"`
			} `json:"tools"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		return "", toolPolicy{}, err
	}
	for _, s := range list.Data {
		if s.DisplayName != display {
			continue
		}
		p := toolPolicy{permissions: map[string]string{}, defaultPermission: s.DefaultMaxPermission}
		for _, t := range s.Tools {
			p.permissions[t.Name] = t.EffectiveMaxPermission
		}
		return s.ID, p, nil
	}
	return "", toolPolicy{}, fmt.Errorf("no claude.ai connector named %q", display)
}

// hostClaudeAIToken is read only for claude.claude_ai_connectors, and refreshed only by the host claude.
func hostClaudeAIToken() (string, time.Time, error) {
	data, err := hostClaudeCredentials()
	if err != nil {
		return "", time.Time{}, err
	}
	var creds struct {
		ClaudeAIOAuth struct {
			AccessToken string `json:"accessToken"`
			ExpiresAt   int64  `json:"expiresAt"` // ms since epoch
		} `json:"claudeAiOauth"`
	}
	if err := json.Unmarshal(data, &creds); err != nil {
		return "", time.Time{}, err
	}
	e := creds.ClaudeAIOAuth
	expires := time.UnixMilli(e.ExpiresAt)
	if e.AccessToken == "" || time.Now().After(expires) {
		return "", time.Time{}, fmt.Errorf(
			"the host claude's claude.ai token expired at %s; use the host claude once to refresh it",
			expires.Format(time.RFC3339),
		)
	}
	return e.AccessToken, expires, nil
}

const hostClaudeKeyringItem = "Claude Code-credentials"

func hostClaudeCredentialsFile() string {
	return filepath.Join(config.HostClaudeDir(), ".credentials.json")
}

// hostClaudeCredentialsPlace says where the host claude keeps its credentials, for mbx mcp status.
func hostClaudeCredentialsPlace() string {
	if runtime.GOOS == "darwin" {
		return secret.Keyring() + ", service " + hostClaudeKeyringItem
	}
	return hostClaudeCredentialsFile()
}

// hostClaudeCredentials reads where the host claude keeps its credentials: the keychain on macOS, else
// .credentials.json in ~/.claude.
func hostClaudeCredentials() ([]byte, error) {
	if runtime.GOOS == "darwin" {
		out, err := keyring.Get(hostClaudeKeyringItem, secret.KeyringAccount())
		if err != nil {
			return nil, fmt.Errorf("read the host claude's credentials from the keychain: %w", err)
		}
		return []byte(out), nil
	}
	data, err := os.ReadFile(hostClaudeCredentialsFile())
	if err != nil {
		return nil, fmt.Errorf("read the host claude's credentials: %w", err)
	}
	return data, nil
}
