package mcpgateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/zalando/go-keyring"
	"golang.org/x/oauth2"

	"github.com/nao23/mbx/internal/config"
	"github.com/nao23/mbx/internal/secret"
	"github.com/nao23/mbx/internal/ui"
)

// Login logs in as MCP clients do (see oauth.go): discovers the authorization server, registers a client
// unless client_id is set, has the user authorize in the browser, and saves the tokens in the keyring.
func Login(name string, s config.MCPServer) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	ui.Step("Log in to "+name, s.URL)

	as, scope, err := discover(ctx, s.URL)
	if err != nil {
		return err
	}
	if s.Scope != "" {
		scope = s.Scope
	}
	ui.Done("authorization server "+as.Issuer, scope)

	cb, err := listenCallback(s.CallbackPort)
	if err != nil {
		return err
	}
	defer cb.close()

	clientID, clientSecret := s.ClientID, ""
	if s.ClientSecretSource != (secret.Source{}) {
		if clientSecret, err = s.ClientSecretSource.Value(); err != nil {
			return err
		}
	}
	if clientID == "" {
		if as.RegistrationEndpoint == "" {
			return fmt.Errorf("%s has no dynamic client registration; set mcp_gateway.servers.%s.client_id", as.Issuer, name)
		}
		if clientID, clientSecret, err = registerClient(ctx, as.RegistrationEndpoint, cb.redirect, scope); err != nil {
			return err
		}
		ui.Done("registered client "+clientID, "dynamic client registration")
	}

	conf := &oauth2.Config{
		ClientID:     clientID,
		ClientSecret: clientSecret,
		Endpoint:     oauth2.Endpoint{AuthURL: as.AuthorizationEndpoint, TokenURL: as.TokenEndpoint},
		RedirectURL:  cb.redirect,
		Scopes:       strings.Fields(scope),
	}
	tok, err := cb.authorize(ctx, conf, s.URL, name)
	if err != nil {
		return err
	}
	l := &login{
		URL:          s.URL,
		TokenURL:     as.TokenEndpoint,
		ClientID:     clientID,
		ClientSecret: clientSecret,
		Scope:        scope,
		AccessToken:  tok.AccessToken,
		RefreshToken: tok.RefreshToken,
		Expiry:       tok.Expiry,
	}
	if err := saveLogin(name, l); err != nil {
		return err
	}
	note := "no refresh token: log in again when it expires"
	if l.RefreshToken != "" {
		note = "the gateway refreshes it"
	}
	ui.Done("logged in to "+name, note)
	return nil
}

// LoginAll logs in to the servers, defined in the config, that mbx isn't logged in to (see LoggedIn), one by
// one.
func LoginAll(cfg *config.Config, servers []string) error {
	done := 0
	for _, name := range servers {
		s, ok := cfg.MCPServer(name)
		if !ok {
			return fmt.Errorf("%s has no url in mcp_gateway.servers or the host's ~/.claude.json (stdio servers aren't supported)", name)
		}
		if ok, err := LoggedIn(name, s.URL); err != nil {
			return err
		} else if ok {
			continue
		}
		if err := Login(name, s); err != nil {
			return err
		}
		done++
	}
	if done == 0 {
		ui.Done("already logged in to all of "+strings.Join(servers, ", "), "")
	}
	return nil
}

func Logout(name string) error {
	found, err := removeLogin(name)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("not logged in to %s (mbx mcp status lists the servers and their logins)", name)
	}
	ui.Done("logged out of "+name, "")
	return nil
}

// LogoutAll logs out of the servers mbx is logged in to.
func LogoutAll(servers []string) error {
	done := 0
	for _, name := range servers {
		found, err := removeLogin(name)
		if err != nil {
			return err
		}
		if found {
			ui.Done("logged out of "+name, "")
			done++
		}
	}
	if done == 0 {
		ui.Done("not logged in to any of "+strings.Join(servers, ", "), "")
	}
	return nil
}

// LoginStatus shows mbx's logins to the servers, defined in the config. It doesn't refresh tokens.
func LoginStatus(cfg *config.Config, servers []string) {
	st, layout := ui.For(os.Stdout), statusTimeLayout
	fmt.Println(st.Bold("MCP servers") + "  " + st.Dim("claude.mcp_servers · mbx's own logins"))
	for _, name := range servers {
		def, _ := cfg.MCPServer(name)
		from := "the host's ~/.claude.json"
		if cfg.MCPGateway.Servers[name].URL != "" {
			from = "mcp_gateway.servers"
		}
		where := fmt.Sprintf("%s, service %s, account %s", secret.Keyring(), keyringService, name)
		l, err := loadLogin(name)
		var ok bool
		var note string
		switch {
		case err != nil:
			note = err.Error()
		case l == nil:
			note, where = "not logged in · run mbx mcp login "+name, where+" (none yet)"
		case l.URL != def.URL:
			note = "logged in at another url (" + l.URL + ") · run mbx mcp login " + name
		case l.valid() && l.Expiry.IsZero():
			ok, note = true, "logged in, no expiry given"
		case l.valid() && l.RefreshToken != "":
			ok, note = true, "logged in, valid until "+l.Expiry.Local().Format(layout)+" · the gateway refreshes it"
		case l.valid():
			ok, note = true, "logged in, valid until "+l.Expiry.Local().Format(layout)+" · no refresh token: log in again after that"
		case l.RefreshToken != "":
			ok, note = true, "logged in, expired · the gateway refreshes it on the next request"
		default:
			note = "the login expired without a refresh token · run mbx mcp login " + name
		}
		statusItem(st, ok, name, note, [2]string{"url", def.URL + st.Dim("  from "+from)}, [2]string{"credentials", where})
	}
}

const statusTimeLayout = "2006-01-02 15:04"

// statusItem prints a line of mbx mcp status, with details below it.
func statusItem(st ui.Style, ok bool, name, note string, details ...[2]string) {
	mark, text := st.OK(), st.Dim(note)
	if !ok {
		mark, text = st.Failed(), st.Red(note)
	}
	fmt.Printf("  %s %s  %s\n", mark, st.Bold(name), text)
	for _, d := range details {
		fmt.Printf("      %s  %s\n", st.Dim(ui.Pad(d[0], 11)), d[1])
	}
}

// LoggedIn reports whether mbx has a usable login to the server at url: not one at another url, or one
// expired that can't be refreshed.
func LoggedIn(server, url string) (bool, error) {
	l, err := loadLogin(server)
	if err != nil || l == nil {
		return false, err
	}
	return l.URL == url && (l.valid() || l.RefreshToken != ""), nil
}

// login is mbx's OAuth login to an MCP server.
type login struct {
	URL          string    `json:"url"` // as configured when logging in
	TokenURL     string    `json:"token_url"`
	ClientID     string    `json:"client_id"`
	ClientSecret string    `json:"client_secret,omitempty"`
	Scope        string    `json:"scope,omitempty"`
	Expiry       time.Time `json:"expiry,omitzero"` // zero if the server didn't say
	AccessToken  string    `json:"-"`               // in their own keyring items
	RefreshToken string    `json:"-"`
}

// valid reports whether the token can be used for another 30 seconds.
func (l *login) valid() bool {
	return l.AccessToken != "" && (l.Expiry.IsZero() || time.Now().Before(l.Expiry.Add(-30*time.Second)))
}

func (l *login) refresh(ctx context.Context) error {
	if l.RefreshToken == "" {
		return errors.New("the token expired and there's no refresh token")
	}
	conf := &oauth2.Config{ClientID: l.ClientID, ClientSecret: l.ClientSecret, Endpoint: oauth2.Endpoint{TokenURL: l.TokenURL}}
	tok, err := conf.TokenSource(ctx, &oauth2.Token{RefreshToken: l.RefreshToken}).Token()
	if err != nil {
		return err
	}
	l.AccessToken, l.Expiry = tok.AccessToken, tok.Expiry
	if tok.RefreshToken != "" {
		l.RefreshToken = tok.RefreshToken // rotated
	}
	return nil
}

// oauthServer is a remote MCP server mbx logs in to itself (mbx mcp login). Requests go to the url logged
// in to, so the token goes only where it was issued for.
type oauthServer struct {
	name string
}

func (s oauthServer) token() (string, time.Time, error) {
	l, err := loadLogin(s.name)
	if err != nil {
		return "", time.Time{}, err
	}
	if l == nil {
		return "", time.Time{}, fmt.Errorf("not logged in to %s; run mbx mcp login %s", s.name, s.name)
	}
	if !l.valid() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := l.refresh(ctx); err != nil {
			return "", time.Time{}, fmt.Errorf("refresh the token for %s: %v; log in again with mbx mcp login %s", s.name, err, s.name)
		}
		if err := saveLogin(s.name, l); err != nil {
			return "", time.Time{}, err
		}
	}
	return l.AccessToken, l.Expiry, nil
}

func (s oauthServer) target(string) (string, toolPolicy, error) {
	l, err := loadLogin(s.name)
	if err != nil {
		return "", toolPolicy{}, err
	}
	if l == nil {
		return "", toolPolicy{}, fmt.Errorf("not logged in to %s; run mbx mcp login %s", s.name, s.name)
	}
	return l.URL, toolPolicy{}, nil
}

func (s oauthServer) prepare(*http.Request, *Registration) {}

// A login takes three keyring items, as go-keyring writes at most about 3 KB per item on macOS: account
// <server> holds the JSON, <server>:access and <server>:refresh the tokens.
const keyringService = "mbx-mcp-gateway"

func loadLogin(server string) (*login, error) {
	data, err := keyring.Get(keyringService, server)
	if errors.Is(err, keyring.ErrNotFound) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("read the login for %s from the keyring: %w", server, err)
	}
	var l login
	if err := json.Unmarshal([]byte(data), &l); err != nil {
		return nil, fmt.Errorf("the keyring's login for %s is unreadable (log in again): %w", server, err)
	}
	if l.AccessToken, err = keyring.Get(keyringService, server+":access"); errors.Is(err, keyring.ErrNotFound) {
		return nil, nil // saved by an older mbx, with the tokens in the JSON
	} else if err != nil {
		return nil, fmt.Errorf("read the token for %s from the keyring: %w", server, err)
	}
	if l.RefreshToken, err = keyring.Get(keyringService, server+":refresh"); err != nil && !errors.Is(err, keyring.ErrNotFound) {
		return nil, fmt.Errorf("read the refresh token for %s from the keyring: %w", server, err)
	}
	return &l, nil
}

func saveLogin(server string, l *login) error {
	data, err := json.Marshal(l)
	if err != nil {
		return err
	}
	items := [][2]string{{server, string(data)}, {server + ":access", l.AccessToken}}
	if l.RefreshToken != "" {
		items = append(items, [2]string{server + ":refresh", l.RefreshToken})
	} else if err := keyring.Delete(keyringService, server+":refresh"); err != nil && !errors.Is(err, keyring.ErrNotFound) {
		return err
	}
	for _, it := range items {
		if err := keyring.Set(keyringService, it[0], it[1]); err != nil {
			return fmt.Errorf("save the login for %s in the keyring: %w", server, err)
		}
	}
	return nil
}

// removeLogin removes the server's login from the keyring, and reports whether there was any.
func removeLogin(server string) (bool, error) {
	found := false
	for _, account := range []string{server, server + ":access", server + ":refresh"} {
		switch err := keyring.Delete(keyringService, account); {
		case err == nil:
			found = true
		case !errors.Is(err, keyring.ErrNotFound):
			return found, fmt.Errorf("remove the login for %s from the keyring: %w", server, err)
		}
	}
	return found, nil
}
