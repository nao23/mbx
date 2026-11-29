package mcpgateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"runtime"
	"strings"

	"golang.org/x/oauth2"

	"github.com/nao23/mbx/internal/ui"
)

// The OAuth steps an MCP client takes to log in: discover the authorization server, register a client,
// and have the user authorize in the browser (with PKCE and the resource parameter).

// authServer is the authorization server metadata (RFC 8414).
type authServer struct {
	Issuer                string `json:"issuer"`
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	RegistrationEndpoint  string `json:"registration_endpoint"`
}

// discover finds the authorization server through the protected resource metadata (RFC 9728),
// named in the 401's WWW-Authenticate or at its well-known URLs. Without it, the server's origin is taken,
// as in earlier MCP specs. scope is what the server asks for, if it says.
func discover(ctx context.Context, serverURL string) (*authServer, string, error) {
	u, err := url.Parse(serverURL)
	if err != nil || u.Host == "" {
		return nil, "", fmt.Errorf("invalid MCP server url %q", serverURL)
	}
	origin := u.Scheme + "://" + u.Host
	path := strings.TrimSuffix(u.Path, "/")

	// The server answers an unauthenticated request with 401, naming its metadata
	challenge := map[string]string{}
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"mbx","version":"1"}}}`
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, serverURL, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if resp, err := http.DefaultClient.Do(req); err == nil {
		resp.Body.Close()
		challenge = authParams(resp.Header.Get("WWW-Authenticate"))
	}

	var resource struct {
		AuthorizationServers []string `json:"authorization_servers"`
		ScopesSupported      []string `json:"scopes_supported"`
	}
	candidates := []string{challenge["resource_metadata"]}
	if path != "" {
		candidates = append(candidates, origin+"/.well-known/oauth-protected-resource"+path)
	}
	candidates = append(candidates, origin+"/.well-known/oauth-protected-resource")
	issuer := origin
	if getJSON(ctx, candidates, &resource) && len(resource.AuthorizationServers) > 0 {
		issuer = strings.TrimSuffix(resource.AuthorizationServers[0], "/")
	}

	iu, err := url.Parse(issuer)
	if err != nil {
		return nil, "", fmt.Errorf("invalid authorization server %q", issuer)
	}
	iOrigin, iPath := iu.Scheme+"://"+iu.Host, strings.TrimSuffix(iu.Path, "/")
	var as authServer
	if !getJSON(
		ctx,
		[]string{
			iOrigin + "/.well-known/oauth-authorization-server" + iPath,
			iOrigin + "/.well-known/openid-configuration" + iPath,
			issuer + "/.well-known/openid-configuration",
		},
		&as,
	) || as.AuthorizationEndpoint == "" || as.TokenEndpoint == "" {
		return nil, "", fmt.Errorf("no OAuth authorization server metadata found for %s (authorization server %s)", serverURL, issuer)
	}
	if as.Issuer == "" {
		as.Issuer = issuer
	}
	scope := challenge["scope"]
	if scope == "" {
		scope = strings.Join(resource.ScopesSupported, " ")
	}
	return &as, scope, nil
}

var authParam = regexp.MustCompile(`(\w+)="([^"]*)"`)

func authParams(header string) map[string]string {
	params := map[string]string{}
	for _, m := range authParam.FindAllStringSubmatch(header, -1) {
		params[m[1]] = m[2]
	}
	return params
}

// getJSON decodes the first URL that answers 200 with JSON into v, and reports whether one did.
func getJSON(ctx context.Context, urls []string, v any) bool {
	for _, u := range urls {
		if u == "" {
			continue
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			continue
		}
		req.Header.Set("Accept", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			continue
		}
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK && json.Unmarshal(data, v) == nil {
			return true
		}
	}
	return false
}

// registerClient registers mbx as a public client (RFC 7591).
func registerClient(ctx context.Context, endpoint, redirect, scope string) (id, secret string, err error) {
	reg := map[string]any{
		"client_name":                "mbx",
		"redirect_uris":              []string{redirect},
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
	}
	if scope != "" {
		reg["scope"] = scope
	}
	data, _ := json.Marshal(reg)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("register a client: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var out struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
	}
	if resp.StatusCode/100 != 2 || json.Unmarshal(body, &out) != nil || out.ClientID == "" {
		return "", "", fmt.Errorf("register a client: %s: %s", resp.Status, bytes.TrimSpace(body))
	}
	return out.ClientID, out.ClientSecret, nil
}

// callback receives the authorization's redirect at http://localhost:<port>/callback. It's opened before
// the client is registered, which needs the redirect URL.
type callback struct {
	listeners []net.Listener
	redirect  string
}

// listenCallback listens on port, or a random one if 0. localhost may resolve to either loopback address.
func listenCallback(port int) (*callback, error) {
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return nil, fmt.Errorf("listen for the OAuth callback: %w (callback_port must be free during the login)", err)
	}
	port = ln.Addr().(*net.TCPAddr).Port
	cb := &callback{listeners: []net.Listener{ln}, redirect: fmt.Sprintf("http://localhost:%d/callback", port)}
	if ln6, err := net.Listen("tcp", fmt.Sprintf("[::1]:%d", port)); err == nil {
		cb.listeners = append(cb.listeners, ln6)
	}
	return cb, nil
}

func (cb *callback) close() {
	for _, l := range cb.listeners {
		l.Close()
	}
}

// authorize has the user authorize in the browser, and exchanges the code for a token. resource is the
// MCP server's URL (RFC 8707, as the MCP spec requires).
func (cb *callback) authorize(ctx context.Context, conf *oauth2.Config, resource, name string) (*oauth2.Token, error) {
	verifier, state := oauth2.GenerateVerifier(), randomHex(32)
	resourceParam := oauth2.SetAuthURLParam("resource", resource)
	authURL := conf.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier), resourceParam)

	codes := make(chan string, 1)
	errs := make(chan error, 1)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		q := req.URL.Query()
		switch {
		case req.URL.Path != "/callback":
			http.NotFound(w, req)
			return
		case q.Get("state") != state:
			http.Error(w, "state mismatch", http.StatusBadRequest)
			return
		case q.Get("error") != "":
			errs <- fmt.Errorf("authorization failed: %s %s", q.Get("error"), q.Get("error_description"))
			fmt.Fprintln(w, "mbx: authorization failed; see the terminal.")
			return
		}
		codes <- q.Get("code")
		fmt.Fprintf(w, "mbx: logged in to %s. You can close this tab.\n", name)
	})}
	for _, l := range cb.listeners {
		go srv.Serve(l)
	}
	defer srv.Close()

	fmt.Printf("  Opening the browser to authorize. If it doesn't open, visit:\n  %s\n", authURL)
	if err := openBrowser(authURL); err != nil {
		ui.Warn("couldn't open the browser: " + err.Error())
	}
	var code string
	select {
	case code = <-codes:
	case err := <-errs:
		return nil, err
	case <-ctx.Done():
		return nil, errors.New("timed out waiting for the authorization in the browser")
	}

	tok, err := conf.Exchange(ctx, code, oauth2.VerifierOption(verifier), resourceParam)
	if err != nil {
		return nil, fmt.Errorf("exchange the authorization code: %w", err)
	}
	return tok, nil
}

// A variable so tests can follow the URL instead
var openBrowser = func(u string) error {
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	}
	return exec.Command(opener, u).Run()
}
