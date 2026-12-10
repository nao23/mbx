# How it works

What mbx sets up in the sandbox, beyond the steps in the README's How it works.

## Network

How mbx sets up the VM's network on top of microsandbox's. The allowlist is `microsandbox_config.network.allow` in the config.

- Traffic to domains not on the allowlist is blocked
- TLS is intercepted (decrypted) only for secret destinations (`api.anthropic.com`, the ECR registry, `github.com`, etc.). Other allowed domains aren't intercepted (`tls.bypass`), as not every client trusts microsandbox's CA (containers get it only through the CA variables mbx sets, and Java and the like use their own trust store)
- microsandbox replaces lists whole when layering configs, so for `network` mbx adds its entries first and passes it as one config
- A rule with only a domain (`github.com`, etc.) allows all ports. To restrict ports, write e.g. `github.com:tcp:443`
- Rules work by domain, IP and port only. microsandbox can't restrict traffic by HTTP method or path (e.g. allow GET but not POST to an API)
- For connections matching a domain rule, microsandbox waits up to 5 seconds for the first bytes sent (to read the SNI or Host and check the connection is to an allowed domain). Protocols where the server speaks first, like SSH, wait 5 seconds on every connection. Connections allowed by an IP rule don't wait

### Hosts mbx adds

A secret's destination is added to the allowlist and to the TLS interception targets. The agent and the features add the hosts they need, on port 443 only (an OTEL endpoint on its URL's port):

| Setting | Hosts |
|---|---|
| `claude` | `api.anthropic.com`, `platform.claude.com`, and the OTEL endpoints in the org's settings |
| `docker.ecr` | The registry, and the S3 bucket holding its image layers (`prod-<region>-starport-layer-bucket.s3.<region>.amazonaws.com`) |
| `github` | `github.com`, `api.github.com`, `codeload.github.com`, `*.githubusercontent.com`, `ghcr.io` |

### GitHub

- `github.allow` adds groups of GitHub hosts, both from GitHub's public `api.github.com/meta`
  - `ssh` allows port 22 to GitHub's git IP ranges as IP rules placed before the domains. GitHub's domains are allowed on port 443 only, so SSH to GitHub (`ssh-keyscan` during builds, etc.) needs it. By IP, it also connects without microsandbox's wait on domain rules
  - `actions_storage` allows the Actions artifact and log storage hosts (`productionresultssa*.blob.core.windows.net`, for `gh run download` and `gh run view --log`). They're Azure Blob Storage accounts, so mbx allows only GitHub's, not `*.blob.core.windows.net`
- git in the VM rewrites `git@github.com:` / `ssh://git@github.com/` to HTTPS, so it uses the token instead of SSH. The token goes by a credential helper rather than in the URLs: in a URL, the placeholder would show in `git remote -v` or a fetch's error, and from there reach the agent's API requests, which msb blocks as a leak. The helper reads `$GH_TOKEN`

## Clone mode

With `clone: true` in the config or `mbx run --clone`, the agent works in a git clone private to the VM instead of the working directory mounted read-write. Nothing it does reaches the host's working tree or `.git`.

- The repository the working directory is in is mounted read-only at `/mnt/mbx/source`
- On the first start, the setup script clones it to `/var/lib/mbx/clone` on the VM's disk, at the commit checked out on the host (a branch, or a detached commit). Uncommitted changes and untracked files aren't carried over; `mbx run` warns when there are some
- The clone is bind-mounted at the repository's path on every start (a bind mount doesn't survive a restart), so the working directory is at the same path as on the host. This also hides the host's files when a mount in `microsandbox_flags` (such as a parent directory) puts them at that path
- The clone gets the host's remotes (`url`, `pushurl`, `fetch`, `push`) except local paths, its branches and remote-tracking branches, and the upstreams on the remotes it gets. The rest of the repository's `.git/config` stays on the host
- Submodules are checked out (nested ones too) at the commits the clone records, cloned from their git dirs in the host's `.git/modules`, so without the network. Their URLs are then set back to `.gitmodules`'. A submodule the host hasn't cloned is left out; one that fails to check out leaves a warning, not a failed start
- The working directory must be in a repository's main working tree: a linked worktree's or a submodule's `.git` points to a git dir that isn't mounted. Git LFS files aren't fetched
- The mode is set when the sandbox is created and labelled on it (`mbx.clone=1`). Reconnecting keeps the mode it was created in, with a warning if the config or flags say otherwise
- The clone is kept while the sandbox is (stopped on exit, unless `--rm`), and goes when it's removed. Push the work (with `github` enabled) before `mbx rm`

## Docker in the VM

- `/var/lib/docker` is an ext4 disk dedicated to the sandbox, since containers can't be created on the root filesystem (overlay)
- The VM's own DNS goes through dnsmasq too, always: on every start, the setup script keeps the nameservers msb wrote to `/etc/resolv.conf` in `/run/mbx/resolv.conf.msb`, starts dnsmasq on `127.0.0.1` forwarding to them, and points `/etc/resolv.conf` at it. dnsmasq asks with EDNS, so the large answers below come back whole. Without it, musl programs in the VM (static binaries such as uv) fail to resolve such names ("Try again"). An image without dnsmasq keeps msb's DNS, with a warning
- Container DNS goes through dnsmasq in the VM (`172.17.0.1`). mbx starts dockerd with `--dns 172.17.0.1` to set this up (if the image's `daemon.json` has `dns`, that's used instead). Some routers answer a non-EDNS query with more than 512 bytes; microsandbox's DNS can't receive it all and returns SERVFAIL, and musl (Alpine-based) containers fail to resolve names. dnsmasq keeps answers small to prevent this
- Containers and `docker build`'s `RUN` steps trust microsandbox's CA (for intercepted hosts like `github.com`): dockerd runs runc through a wrapper that mounts the VM's CA bundle at `/dev/mbx-ca-bundle.crt` and points `SSL_CERT_FILE`, `GIT_SSL_CAINFO`, `CURL_CA_BUNDLE` and `REQUESTS_CA_BUNDLE` at it, and `NODE_EXTRA_CA_CERTS` at the CA alone (`/dev/mbx-ca.crt`), unless the container sets them. Nothing is left in built images. Tools with their own trust store (Java, etc.) don't use it
- Binaries for other architectures run under QEMU (user mode). Speed is about a third to a quarter of native

## Sharing with the host's `~/.claude`

Claude Code's config dir (`CLAUDE_CONFIG_DIR`) lives in the VM, with only parts of the host's `~/.claude` overlaid.

| Host | In the VM | Access |
|---|---|---|
| `projects/`, `file-history/`, `history.jsonl` | Same layout | Read-write |
| `CLAUDE.md`, `settings.json` | Same layout | Read-only |
| `remote-settings-consent.json` | Same layout | Read-only |
| `skills/<name>` in `host_share.skills` | Same layout | Read-only |

Skills are shared only when listed in `host_share.skills` (`["*"]` for all), as some rely on host tools that aren't in the VM. Each is mounted from where its symlink points, as a symlink out of `~/.claude` would dangle in the VM. Only directories with `SKILL.md` count as skills; others in `skills/` (such as org-synced ones) aren't shared.

Everything else, such as `.claude.json` and the plugin cache, is created in the VM and removed with the sandbox. Files that `settings.json` refers to (a status line script, hooks, etc.) aren't mounted; add them with `microsandbox_flags.volume`, at the path `settings.json` names.

`projects/` is mounted whole, so claude in the VM creates the working directory's session directory there itself, only when it starts a session. This also means the VM can read and write the session history of every project, not just the working directory's.

## MCP gateway

claude in the VM uses remote MCP servers and claude.ai connectors through an MCP gateway on the host (`mbx mcp-gw`), which forwards the requests with the tokens, so they stay out of the VM. `mbx run` starts it when needed.

### How the VM reaches it

The gateway opens a unix socket for each sandbox, which msb exposes to that sandbox only, at a vsock port. In the VM, socat relays `127.0.0.1:<mcp_gateway.port>` to it, and claude's MCP config points there. So the VM holds no credentials, other sandboxes can't use its servers, and the socket tells the gateway which sandbox a request comes from. A custom image needs `socat` for MCP servers.

### Server definitions

```yaml
mcp_gateway:
  port: 41837
  servers:
    sentry:
      url: https://mcp.example.com/mcp
      client_id: abc123            # for a server without dynamic client registration
      callback_port: 13579         # the redirect port registered for client_id
      client_secret_source: {}     # for a confidential client_id (a secret source, as in secret_sources)
      scope: ""                    # default: what the server asks for
```

A server in `claude.mcp_servers` is defined by its `mcp_gateway.servers` entry, with what the entry leaves out taken from the host claude's user-scope server of the same name (`mcpServers` in `~/.claude.json`, as added with `claude mcp add --scope user`): the `url`, and when the url is the same, `client_id` and `callback_port` (`oauth.clientId` and `oauth.callbackPort`). So a server the host's claude already has needs no entry. Only the definition is read from there; the host claude's tokens aren't used.

### Tokens

- **`mcp_servers`: mbx's own login.** Log in once with `mbx mcp login [<server>]` (without one, to the servers in `claude.mcp_servers` not logged in to; `mbx mcp logout` likewise logs out of them all). Without a login, `mbx run` warns and the server fails to connect in the VM; logging in then and reconnecting (`/mcp` in claude) makes it work, as the gateway reads the login on each connection until it has one. mbx finds the server's OAuth authorization server as MCP clients do (its protected resource metadata, then the authorization server's metadata), registers itself as a client by dynamic client registration unless `client_id` is set, and opens the browser to authorize, with PKCE. The redirect goes to `http://localhost:<callback_port>/callback` (a random port by default; servers whose `client_id` was registered with a fixed redirect need that port). The login is saved in the keyring under service `mbx-mcp-gateway`: account `<server>` holds the login (url, client, expiry), and `<server>:access` and `<server>:refresh` the tokens. On Linux without a Secret Service (WSL2, a server without a desktop), these go instead in files named after the accounts in `~/.local/state/mbx/mcp-gateway/logins/`, readable by you only, as Claude Code keeps its own credentials in a file there. The gateway refreshes them when they expire. Changing `url` needs a new login
- **`claude_ai_connectors`: the host claude's claude.ai token.** claude.ai connectors can only be used with the claude.ai login, so the gateway reads the host claude's token (from the keychain on macOS, `~/.claude/.credentials.json` on Linux) only for these. The gateway doesn't refresh it, so when it expires, use the host's claude once (`mbx mcp` shows expiry)

### claude.ai connectors

Connectors get the same names in the VM as on the host (`claude_ai_Slack`), so tool names (`mcp__claude_ai_Slack__...`) and permission settings in `settings.json` match the host's. Tools blocked on claude.ai are removed from the list by the gateway, and calls to them are refused.

### Restarting

Run `mbx mcp-gw restart` after changing a connector's tool permissions on claude.ai, logging in to a server at a new url, or updating mbx.

### stdio servers

Only remote (HTTP) servers go through the gateway. A stdio server in a repository's `.mcp.json` is started by claude in the VM itself, so it runs if the image has its runtime and the network allows what it needs.

## Integrations

`integrations` connects tools on the host to sandboxes. Unlike features, which set up what's in the VM, they work on the host, so turning one on applies to an existing sandbox from its next start.

### ssh

`integrations.ssh` lets `ssh -F ~/.local/state/mbx/ssh/config <sandbox>` reach a running sandbox, for tools that work over ssh.

- The ssh config reaches a sandbox through `msb ssh serve --stdio <sandbox>`, which serves ssh on the host and runs the session in the VM. `msb exec` doesn't do here: without a terminal on both ends, it holds back output until the command exits
- Only a running sandbox is reached. `msb ssh serve` would start a stopped one, but without what `mbx run` does on start (fetching the secrets, the setup script). It also keeps a tool that reconnects on its own (like hc) from starting the sandbox again right after it's stopped
- The key is mbx's own (`~/.local/state/mbx/ssh/id_ed25519`), not from `~/.ssh`, and outside the directories mounted in VMs. `msb ssh authorize` adds it to `~/.microsandbox/ssh/authorized_keys`, which covers all sandboxes. That gives nothing `msb exec` doesn't already, as `msb ssh serve` runs on the host, as long as no `msb ssh serve --port` listens where a VM can reach it
- Each sandbox's host key is kept in `~/.local/state/mbx/ssh/known_hosts` on first connect, and dropped when mbx removes the sandbox, so one made again under the same name can be reached

### Herdr app

`integrations.herdr-app` (which turns on ssh) adds each sandbox to the Herdr app (not the TUI herdr) as an hc machine named `vm-` and a hash of the sandbox name (its space is named after the working directory), reached over ssh (`hc machine add --via 'ssh -o BatchMode=yes -F … <sandbox>' --install`, as hc's line must ask nothing), after the sandbox starts.

- hc is installed in the VM on the first start (and linked into `/usr/local/bin`), and runs its own herdr-core there. That core starts terminals in the VM only, so hc used from inside the sandbox (by an agent, say) opens terminals that stay in the sandbox; with the `herdr.space` label, they show in the app as tabs of a space on that machine. claude is told this in its sandbox prompt
- From the host, `hc run --on <sandbox> …` and `herdr-app do space.new --machine <sandbox>` start terminals in the VM
- Terminals hc starts in the VM get the environment of its herdr-core (started over ssh), not the sandbox's (`msb exec`'s: the config's `env`, the agent's, the CA variables, the tokens' placeholders). So on each start, mbx writes the sandbox's to `/etc/profile.d/mbx-sandbox-env.sh`, for login shells, and starts the agent with it (`hc run … -- env K=V … claude …`). Commands hc starts directly (not in a shell) don't get it
- New terminals in the VM (the app's new tabs and splits there) get bash as a login shell (`bash -l`) when the image has it, set in hc's config in the VM (`~/.config/herdr-core/config.toml`), so they read that file. `/etc/profile` resets `PATH`, and the file sets it back. Without bash, hc's shell is sh, as msb's sessions don't set `$SHELL`
- `integrations.herdr-app.shell` (say `zsh`) replaces bash. Not every login shell reads `/etc/profile.d` (zsh doesn't), so hc's shell is set to `sh -c '. /etc/profile.d/mbx-sandbox-env.sh; exec zsh -l'`, which reads the env file first. A shell the VM lacks falls back to bash. It's set when the machine is added on a start, so a change applies from the next one
- The machine isn't added with `--temp`, as the app leaves such machines out. Instead, mbx removes it (if it's the one mbx added) when the sandbox stops, on `mbx run`'s exit or with `mbx stop`, as hc can't reach it then. It's removed just before the stop, which takes seconds, so the app drops it (and its spaces) right away. The next start adds it again
- A machine left from a sandbox stopped without mbx is kept; on start, mbx waits for hc to reach it again
- Splitting panes and other changes to the app's window go through the host's `herdr-app`, which the VM can't reach

#### Starting the agent in a space

`mbx run` starts the agent in the app instead of in its own terminal:

1. The sandbox's space (named after the working directory, on its machine) is made on first use, with a shell in the VM as its first tab
2. The agent is started with `hc run --on <sandbox> --label herdr.space=<space>` as a tab of that space, and focused. It's started with hc rather than by the app, which runs commands in a login shell that stays after they exit
3. When `mbx run` was started in the app, its own pane is put away (`terminal.park`) while the agent runs; its terminal keeps running
4. `mbx run` waits for the agent to exit. Then it brings its pane back as a tab of its space (by labeling its terminal with the space's `herdr.space`), focuses it, stops (or with `--rm`, removes) the sandbox as usual, and exits with the agent's exit code. A pane that was a tab of its own gets its name and place back. One from a split can't be put back in it, so it's a new tab right of the one it was in. If `mbx run` is killed before that, its terminal stays put away; `hc ls` lists it

Ctrl+C in `mbx run`'s terminal (while it's put away, with `hc keys <terminal> ctrl+c`) ends the agent, and `mbx run` goes on as when it exits (exiting with 130).

The agent's terminal carries the space's `herdr.space` label, so the agent finds its space with `hc get $HC_TERMINAL_ID` and adds tabs to it.
