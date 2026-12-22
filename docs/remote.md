# Remote access

The CLI and web board can control a Kontora daemon on another machine. Use a trusted private network, such as a Tailscale tailnet. Keep the default loopback listener if you only need local access.

Anyone who can access an unprotected API can start agents with the daemon's permissions. Worktrees do not limit those permissions.

For browser access over HTTPS, use [native Pocket ID sign-in](#sign-in-with-pocket-id) or keep your [OAuth2 Proxy deployment](#sign-in-through-oauth2-proxy).
For direct access from the CLI or browser without native sign-in, use the legacy shared-token setup below. Use TLS outside an encrypted private network.

To run tickets on several machines from one browser, [connect their boards](#use-one-board-for-several-servers).

## Configure the daemon host

These steps are for legacy shared-token access. For native Pocket ID, follow the [native sign-in setup](#set-up-native-sign-in) instead.

Set `web.host` to the host's private-network address. Replace the example address below with yours:

```yaml
web:
  enabled: true
  host: 100.64.0.10
  port: 8080
```

To keep local CLI and TUI access without binding the LAN address, replace
`web.host` with `web.listen_hosts`. Include loopback and the tailnet IP:

```yaml
web:
  enabled: true
  listen_hosts: [127.0.0.1, 100.64.0.10]
  port: 8080
```

Tailscale can come up after the daemon: Kontora serves loopback at once and adds the tailnet address when it becomes available, without a restart.

Give the daemon a long random token. Use a [private web token file](configuration.md#web-token-file)
or supply `KONTORA_WEB_TOKEN` through your shell or service manager. Keep the token
out of shared config and shell history. At startup, a nonblank `KONTORA_WEB_TOKEN`
overrides `web.token`, including a file reference.

```sh
kontora start
```

Changing the listener or token requires a restart. The daemon must have Git, tmux, the agent binaries, agent credentials, and the repositories it will work on.

If clients use a DNS name that is not the machine's hostname, add it to `web.allowed_hosts`. See [Host and origin checks](configuration.md#host-and-origin-checks), especially when using a reverse proxy. A Host allowlist does not replace authentication.

For a container, publish the port on loopback unless you have configured remote protection, for example `-p 127.0.0.1:8080:8080`. The image listens on all container interfaces. Repository paths must exist inside the container, and configuration, credentials, tickets, logs, and worktrees need appropriate persistent mounts.

## Connect from the CLI

These steps are for legacy shared-token access. With native Pocket ID, use a
[loopback connection with a loopback `Host`](#use-the-board-and-local-clients).

If the daemon listens only on a tailnet address, set `--url` or `KONTORA_URL`
even on the daemon host. Automatic local connections use loopback only.
Remote mode does not check local `tickets_dir`.

If the daemon requires a bearer token, supply it with `--token` or
`KONTORA_TOKEN`. The client token variable is different from the daemon's
`KONTORA_WEB_TOKEN`.

With those variables set:

```sh
kontora ls --static
kontora view TICKET_ID
kontora logs TICKET_ID
kontora attach TICKET_ID
```

Replace `TICKET_ID` with an ID from the list. Remote mode needs no local config file or local copy of the repository.

Paths refer to the daemon host, not your client machine. For example, after replacing this repository path:

```sh
kontora new --status open --path /srv/projects/myrepo "Add a health check endpoint"
```

Keep `--status open` for a draft. Remote `new` can start an ordinary ticket immediately, even with `auto_pick_up: false`. Remote `init` also defaults to `todo` for ordinary tickets. It requires `--path` even for epics.

See the [CLI reference](cli.md#remote-mode) for supported commands. Setup, daemon startup, and operations on local ticket files must run on the daemon host.

## Connect from a browser

These steps are for legacy shared-token sign-in. If the board uses Pocket ID, open its clean HTTPS URL and follow the sign-in instructions for that setup.

Open `http://HOST:PORT/?token=SECRET`, replacing all three placeholders. Treat this URL as a credential; do not share it or put it in screenshots. On successful sign-in, Kontora removes the token from the URL and sets a `kontora_token` session cookie for API requests, event streams, and terminal connections. The cookie contains a session credential, not the shared token.

The session survives a browser restart but expires 30 days after sign-in or when the daemon restarts, whichever comes first. Sign in again when prompted. Expiration is checked on new requests and connections; it does not close an already-open stream.

Cookies are scoped to a hostname, not a port. A service on another port of the same hostname may receive or overwrite the cookie. The cookie cannot sign in to a different daemon instance, but another service that receives it could use it against the daemon that issued it until it expires. Use a dedicated hostname for Kontora, especially when other services are untrusted or you run multiple daemons.

When a token is configured, `/api/*` and `/ws/*` require authentication. The static page and `GET /health` stay public. Without a token, the API is open to clients that can reach it and pass the Host/origin checks. To skip sign-in only on the daemon host, set [`web.trust_loopback`](configuration.md#skip-the-token-on-this-machine). Do not set it if a proxy on that host forwards remote requests to Kontora.

## Use one board for several servers

Connect MacBook to Studio only if you trust every MacBook board operator with
shell access on Studio. Operators can start agents and type into Studio terminals.

Set `web.enabled: true` on both machines. Protect each board with its own
[daemon token](configuration.md#web-token-file) or [Pocket ID](#sign-in-with-pocket-id).
Restricted authority mode does not support remote servers.

### Connect MacBook to Studio

1. Generate one token on MacBook, separate from both web logins. Copy the file
   securely to the same path on Studio. Restrict each copy to the daemon user.

    ```sh
    mkdir -p ~/.kontora/tokens
    (umask 077; openssl rand -hex 32 > ~/.kontora/tokens/macbook-to-studio)
    ```

2. Add this to Studio's `config.yaml`:

    ```yaml
    remote_access:
      id: studio
      clients:
        - name: MacBook
          token_file: ~/.kontora/tokens/macbook-to-studio
    ```

3. On MacBook, open an SSH tunnel to Studio's loopback listener. Replace
   `studio` with your SSH host and `8080` with Studio's `web.port`.
   Keep the tunnel open while you use the board.

    ```sh
    ssh -N -o ExitOnForwardFailure=yes -L 127.0.0.1:18080:127.0.0.1:8080 studio
    ```

4. Add this to MacBook's `config.yaml`:

    ```yaml
    remote_servers:
      - name: Studio
        id: studio
        url: http://127.0.0.1:18080
        token_file: ~/.kontora/tokens/macbook-to-studio
        color: mauve
    ```

5. Restart both daemons. Open **New ticket** on MacBook and check that
   **Machine** lists Studio.

If Studio uses native Pocket ID, use the tunnel. Its public hostname rejects
[peer requests](api.md#peer-api). Otherwise, you can set `url` to a
[verified HTTPS origin](configuration.md#remote-servers) instead. Add the hostname to Studio's `web.allowed_hosts`. Connect the HTTPS proxy
to Kontora over loopback. Preserve `Host`, `Authorization` and `X-Kontora-Board`.
Set `X-Forwarded-Proto` to `https`, disable event buffering and forward WebSocket upgrades.

Studio shares only its primary tickets. Add other servers directly, even if Studio
already lists them. For access in the opposite direction, reverse the roles and
use a new token.

To revoke access, remove MacBook from Studio's `remote_access.clients` and restart
Studio. To rotate the token, replace both copies and restart both daemons.

### Run and review a ticket

**New ticket** defaults to the local machine. **Machine** appears only if you
configure servers. Select **Studio** to use its projects, workflows and agents.
Switching machines keeps the title and body but resets machine-specific choices.

Studio stores the ticket and attachments. MacBook creates no local copy.
Select **Run on Studio** to start the agent in Studio's worktree. Open the Studio
card to pause or retry the run, read activity and logs, or use the terminal.
To change the run settings first, drag an **Open** ticket to **In progress**.
You can change the workflow, agent, branch and base branch before starting the run.
If Studio runs an older version, update Kontora on Studio to edit the base branch.
**Move to…** discards edits from this form and opens the destination settings for the saved ticket.

Drag a Studio ticket from **Human review** to **Done** to open its review.
Read the outcome and select **Mark done**. If Studio rejects a stale review,
read the updated outcome before completing it.

You can also release a workflow wait, restart a workflow, or archive, restore
and delete a ticket on Studio. Confirmations name Studio. The changes never
affect a MacBook ticket with the same ID. If Studio runs an older version
without one of these actions, the board asks you to upgrade Kontora on Studio.

Use `machine:=Studio` to filter cards. The filter leaves **Open** tickets from
all machines visible. **Needs input** includes Studio runs.

Studio runs use no MacBook workers and cannot satisfy MacBook dependencies.
To change machines, [move the ticket](#move-an-existing-ticket-between-machines). Bulk actions, the review queue,
Plannotator, Settings, Bots and Automations stay local.
Only the web board combines servers. Connect the CLI or terminal user
interface (TUI) directly to the daemon that owns the ticket.

### Move an existing ticket between machines

Upgrade both daemons and all local CLI installations before moving tickets.
By default, every operator on a connected client board can move tickets in either
direction. This also applies to existing clients. Moves include custom fields and notes.

To disable moves from the MacBook board, set `ticket_transfer: off` on Studio's
MacBook entry and restart Studio:

```yaml
remote_access:
  id: studio
  clients:
    - name: MacBook
      token_file: ~/.kontora/tokens/macbook-to-studio
      ticket_transfer: off
```

Keep the existing transport and token. If you also use the Studio board, set
`ticket_transfer: off` on MacBook for its Studio client to disable moves there too.

Use a separate primary folder for each daemon. If you sync those folders, remove
the other machine's folder from `secondary_tickets_dirs` first. Check for
dependencies that rely on that folder before removing it. Do not edit synced
replicas or use older clients to write tickets during a transfer.

1. Open **More actions** on the card or ticket page and select **Move to…**.
   Both daemons must be online. If the ticket cannot move, the dialog explains why.
2. If the ticket still lists an interrupted run, select **Prepare move**.
   The owner clears the run record only after it verifies that the run stopped.
   The ticket stays Open even if you cancel the move.
3. Review the destination repository, branch, agent and workflow. Change settings that do not apply there.
4. Choose **Move only** to leave the ticket Open, or **Move & run** to start
   the workflow from the beginning. A failed run request does not undo the move.

The [transfer rules](tickets.md#move-between-servers) explain what stays behind.
If the connection drops, reconnect and select **Check status**. Do not copy the
file or start another transfer. Checking the move never requests a run.

### Use Studio's plugins on MacBook

Studio runs its own plugins and keeps their state, provider credentials and
command receipts. MacBook needs neither the packages nor the credentials.
Existing connections have no plugin access.

1. With the existing config, upgrade Kontora on Studio and any clients that
   read Studio's config. Older versions reject `plugin_access`.
2. Upgrade Kontora on MacBook and reload the web board.
3. On Studio, add `plugin_access: views` to MacBook's entry under
   `remote_access.clients`. Restart Studio. For the connection above, the
   entry now looks like this:

    ```yaml
    remote_access:
      id: studio
      clients:
        - name: MacBook
          token_file: ~/.kontora/tokens/macbook-to-studio
          plugin_access: views
    ```

4. Open a Studio ticket on MacBook. Check the machine, package versions and
   status. Depending on the package, you can see card badges, ticket panels,
   tabs and workflow evidence.
5. To allow ticket commands, review the [access rules](configuration.md#remote-plugin-access)
   first. Change `views` to `commands` and restart Studio.

Views with the `review_report` feature and all commands they list stay on
Studio, even if another view lists the same command.

Check the machine and ticket ID before confirming a command. A Studio ticket
is primary on Studio. A local ticket with the same ID has separate views and
commands. Tickets from secondary folders have neither.

Studio checks the ticket revision you inspected, even if the command waits
for a busy plugin. If Studio rejects a stale revision, inspect the updated
view and confirm again.

Studio sends plugin updates separately from card updates. Cards still update
if Studio lacks plugin support or only the plugin stream disconnects.
MacBook keeps Studio's plugin commands disabled until the stream reconnects
and the board refreshes Studio's catalog and views. If the catalog request
fails, select **Reload plugins on Studio** to retry only that server.

### Recover a plugin command

Before sending a remote command, the board saves its request ID in the tab's
session storage. If the browser cannot save the ID, the board does not send
the command.

If the reply is missing or unreadable, the command may still finish on Studio.
Return to the original Studio ticket in the same browser tab and select
**Check status**. This works after a page reload, even if Studio removed the
plugin. Keep the tab open until you have the result.

The board never resends the command automatically or tries a local plugin.
**Check status** only reads the original receipt. Studio still requires
`commands` access for the same client. If the result is uncertain or
unavailable, check Studio and the provider before starting another request.

### If Studio disconnects

Studio keeps running its agents even if you close the browser or the tunnel.
Studio cards already on screen become read-only and no longer count toward
live totals. Other sources stay usable, even if Studio rejects the token.
MacBook retries the connection automatically. Select **Retry** to check sooner.
The board shows why the last attempt failed, for example
`Connection refused by 127.0.0.1:18080`. MacBook's daemon log records each time
the connection opens, closes or fails for a new reason. To test every server
from the command line, run `kontora doctor` on MacBook.

The board never queues offline writes or replays terminal input. If a reply
is lost, check Studio before repeating the action. For an unconfirmed creation,
the board keeps your draft. Select **I checked** and submit again only if Studio
did not create the ticket.

### Connect Studio to MacBook over a tailnet without HTTPS

In this direction, Studio operators get shell access on MacBook. Studio can use
native Pocket ID. MacBook must use a separate web token because native Pocket ID
owners accept peers only over loopback.

The peer token travels as plain HTTP inside Tailscale's WireGuard tunnel.
Kontora trusts the IP ranges `100.64.0.0/10` and `fd7a:115c:a1e0::/48`.
It does not check the network interface or verify that WireGuard protects the
connection. Use this option only if both machines route these addresses through
Tailscale.

Generate a new `studio-to-macbook` token and copy it securely as above. On
MacBook, keep your web token and replace `web.host` with `web.listen_hosts`.
Use MacBook's Tailscale IP in both examples, not a MagicDNS name.

```yaml
web:
  enabled: true
  listen_hosts: [127.0.0.1, 100.68.187.116]
  port: 8080
remote_access:
  id: macbook
  clients:
    - name: Studio
      transport: tailnet-http
      token_file: ~/.kontora/tokens/studio-to-macbook
```

On Studio, add MacBook to `remote_servers`:

```yaml
remote_servers:
  - name: MacBook
    id: macbook
    url: http://100.68.187.116:8080
    transport: tailnet-http
    token_file: ~/.kontora/tokens/studio-to-macbook
```

Restart both daemons and open Studio's board to see MacBook's tickets.

## Sign in with Pocket ID

Kontora can sign operators in with Pocket ID behind an HTTPS route on port 443.
Native sign-in needs no OAuth2 Proxy, Nginx token include, or separate cookie secret.
If you already use [OAuth2 Proxy](#sign-in-through-oauth2-proxy), you can keep that setup without enabling native sign-in.

### Set up native sign-in

1. Choose one DNS hostname for the HTTPS board. Set `web.allowed_hosts` to that hostname in `config.yaml`. Do not use a scheme, port, path, wildcard, IP address, or loopback name:

    ```yaml
    web:
      enabled: true
      allowed_hosts:
        - kontora.example.com
    ```

2. In Pocket ID, create a confidential OpenID Connect (OIDC) client. Leave **Public Client** off and enable **PKCE** (Proof Key for Code Exchange). Register `https://kontora.example.com/auth/pocket-id/callback`. Replace `kontora.example.com` with your board hostname in lowercase. Kontora derives the callback from `web.allowed_hosts`.
3. Restrict the client to a [group of trusted operators](https://pocket-id.org/docs/configuration/allowed-groups). Do not select **All Users**. Every admitted operator gets full board access, including agent launch, writable terminals, and Raw Settings. Native sign-in does not provide per-operator permissions or named approvals.
4. Save the issuer URL, client ID, and client secret in a [private Pocket ID config file](configuration.md#pocket-id-config-file). Each credential can also come from its own private file.
5. Set the private file path in `config.yaml`. For a file next to the main config in a `pocket-id` subdirectory, use:

    ```yaml
    pocket_id: ./pocket-id/pocket-id.yaml
    ```

    Check the ingress requirements below before starting Kontora as the daemon user.

Native sign-in requires `web.enabled` and cannot run with restricted authority mode or bb embedding (`web.bb_origin`). Kontora fails startup if the private config is invalid or Pocket ID discovery fails.

To rotate the client credentials, update the private config or the referenced files and restart Kontora. A settings reload does not pick up the new credentials. If you replace the client, configure the same callback, PKCE, and operator group on the replacement client.

### Keep the existing HTTPS route

Keep the board hostname and TLS certificate. The public HTTPS route must use
port 443 because Kontora derives the callback URL from the hostname alone.
The backend listener can use a different port. If the ingress connects over
the LAN, keep the backend listener reachable from the ingress.

- Expose the board at `/` and forward `/auth/pocket-id/` to Kontora on the same hostname. Preserve callback query parameters on the request. Do not send the callback to OAuth2 Proxy.
- Preserve the original `Host`, `Origin`, and Fetch Metadata headers. At the TLS ingress, overwrite `X-Forwarded-Proto` with `https`. Kontora also accepts `wss` on WebSocket upgrades from proxies such as Traefik. Pass `Cookie` and `Set-Cookie` through. Do not inject a daemon bearer token.
- Rate-limit requests to `/auth/pocket-id/start` per client at the trusted ingress. Use the client address from the connection or a trusted upstream proxy. Do not trust forwarding headers from clients. This limits how quickly one client can fill the shared pool of pending sign-ins.
- Disable buffering for event streams and forward both ticket and automation WebSocket upgrades. Set idle timeouts for the board and Assistant streams and both terminals.
- Restrict backend access to trusted traffic. If the ingress forwards over LAN HTTP, that hop does not encrypt the session cookie. Use an encrypted backend connection if the network is not trusted.
- Omit query strings from ingress logs, including error logs, or redact all Pocket ID callback query parameters. Redact `Authorization`, `Cookie`, and `Set-Cookie` headers. Do not cache protected responses.

### Use the board and local clients

Open the clean HTTPS board URL and select **Sign in with Pocket ID**. Kontora sets a `Secure`, `HttpOnly`, `SameSite=Lax` session cookie. The session expires 14 days after sign-in. A daemon restart ends the session early. Removing an operator from the Pocket ID group blocks new sign-ins but does not end an existing session.

Select **Sign out** in the board header or under **More** on a phone. Kontora ends the local session and rejects new requests using the old cookie, including a copied cookie. Sign-out does not sign you out of Pocket ID. Neither sign-out nor expiry closes streams or terminals that are already open.

The board's protected API routes, event streams, and WebSockets return `401` without a valid session on the board hostname. Kontora does not accept a daemon bearer token, a legacy `kontora_token` cookie, or `?token=` there. Session-authenticated writes and WebSocket upgrades require the exact HTTPS board origin.

The Assistant needs a listener reachable over loopback. If no daemon token is set, Kontora generates one for the Assistant at startup. Kontora also generates one if the configured token ends in a space or tab.

For daemon-backed CLI and terminal UI (TUI) access, configure your own daemon token. Follow the [local CLI token rules](cli.md#local-daemon-connections) to supply it. Kontora accepts bearer tokens only in `Authorization: Bearer`, with both a real loopback peer address and a loopback `Host`. Use `localhost`, `127.0.0.1`, or `[::1]` as the host. Forwarded client IP headers do not count. Do not point `--url` or `KONTORA_URL` at the board hostname for bearer access.

After an approved rollout, check that a group member can sign in and a nonmember cannot. Verify the live board, a ticket terminal, and an automation terminal. Sign out and confirm that a new board request prompts you to sign in again.

## Sign in through OAuth2 Proxy

Keep this option for existing proxy deployments. Omit `pocket_id` from `config.yaml` and start Kontora without `--pocket-id-config`. Nginx checks the OAuth2 Proxy session on each new request. After a successful check, Nginx sends the daemon token to Kontora.

Every admitted operator gets full board access, including agent launch, writable terminals, and raw Settings. The proxy keeps the daemon token out of browser traffic. It does not isolate operators who can run commands as the daemon's operating system user. Kontora does not receive the Pocket ID identity or use it to attribute approvals. Use this setup for a board with a shared bearer token. A board that requires separate operator credentials needs a different setup.

Tested with Pocket ID 2.7.0, OAuth2 Proxy 7.15.0, and Nginx 1.28.3. Passkey sign-in and both terminal routes worked with HTTP/2 enabled in Chromium 158. A separate expiry test used a 20-second session.

### Configure Pocket ID

Choose the board's HTTPS hostname first. Replace `kontora.example.com` with that hostname throughout this recipe.

1. Create a group such as `kontora-operators` and add the operators. Each operator needs a verified email in Pocket ID.
2. Create a confidential OpenID Connect (OIDC) client. Leave **Public Client** off. Turn on **PKCE** and **Requires re-authentication**. Pocket ID then requires a passkey for each new proxy sign-in, even if the operator already has a Pocket ID session.
3. Set the client's only callback URL to `https://kontora.example.com/oauth2/callback`, using your board hostname. Use the same complete URL for `redirect_url` in OAuth2 Proxy.
4. In the client's **Allowed User Groups** settings, restrict access to `kontora-operators` only and save. See [Restrict an OIDC client to user groups](https://pocket-id.org/docs/configuration/allowed-groups). Do not select **All Users**.
5. Copy the client ID and store the client secret for OAuth2 Proxy. OAuth2 Proxy uses S256 Proof Key for Code Exchange (PKCE) with this client.

### Configure the private services

The examples below run Nginx, OAuth2 Proxy, and Kontora as processes on one host. Only Nginx listens on the operator network.

If you run separate containers, bind Kontora and OAuth2 Proxy to addresses reachable from Nginx on a private container network. Change Nginx's upstream addresses to match. Do not publish ports `8080` or `4180`. If you publish Nginx's HTTPS port, publish it only on the host's operator-network address.

Set the Kontora listener to loopback. Add the exact browser hostname to `web.allowed_hosts`:

```yaml
web:
  enabled: true
  host: 127.0.0.1
  port: 8080
  allowed_hosts:
    - kontora.example.com
```

Choose how the daemon gets its token. Raw Settings can show a literal token in
YAML even if an environment variable overrides it. If you are removing a literal,
first set `KONTORA_TOKEN` for the local CLI and TUI to the token the daemon will use.

- Service environment: Remove `web.token` from YAML. Set `KONTORA_WEB_TOKEN` in
  the daemon's service environment.
- Private file: First upgrade the daemon and any clients that read the config.
  Put the token in `/run/secrets/kontora-web-token` or another path outside the
  checkout. Limit access to the daemon user and administrators. Add this line
  inside the existing `web` block, replacing any literal `token` entry:

    ```yaml
    token: { file: /run/secrets/kontora-web-token }
    ```

    If set, remove `KONTORA_WEB_TOKEN` from the daemon's service environment.
    See [Web token file](configuration.md#web-token-file) for file requirements.

Prepare the private Nginx include below with the same token before restarting Kontora.

Save this OAuth2 Proxy configuration as `oauth2-proxy.cfg`. Replace the entire `oidc_issuer_url` value with your Pocket ID issuer URL. Set `redirect_url` to the exact callback URL registered in Pocket ID. Use TLS certificates that the browser and OAuth2 Proxy trust.

```toml
provider = "oidc"
oidc_issuer_url = "https://id.example.com"
client_id = "REPLACE_WITH_POCKET_ID_CLIENT_ID"
redirect_url = "https://kontora.example.com/oauth2/callback"
scope = "openid email profile"
code_challenge_method = "S256"
insecure_oidc_skip_nonce = false
# Pocket ID restricts access on this client. The proxy accepts any email domain.
email_domains = ["*"]
http_address = "127.0.0.1:4180"
reverse_proxy = true
upstreams = ["static://401"]
pass_basic_auth = false
pass_user_headers = false
skip_jwt_bearer_tokens = false
cookie_name = "__Host-kontora_oidc"
cookie_secure = true
cookie_httponly = true
cookie_samesite = "lax"
cookie_expire = "1h"
cookie_refresh = "0s"
cookie_csrf_per_request = true
cookie_csrf_per_request_limit = 5
session_cookie_minimal = true
request_logging = false
```

Set `OAUTH2_PROXY_CLIENT_SECRET` to the Pocket ID client secret in the proxy's service environment. Set `OAUTH2_PROXY_COOKIE_SECRET` to a separate random value. Generate it with `openssl rand -base64 32 | tr '+/' '-_'` and store it as a secret. Start OAuth2 Proxy with `oauth2-proxy --config=/path/to/oauth2-proxy.cfg`. Do not configure bearer, IP, or route exemptions.

#### Read the client credentials from files

Use this option if you provision Pocket ID credentials as files. OAuth2 Proxy
7.15.0 reads the client secret from a file, but has no `client_id_file` setting.
The launcher sets `OAUTH2_PROXY_CLIENT_ID` from the ID file and passes the secret
file path to OAuth2 Proxy.

1. Put the credentials in two files outside the checkout. Put only the client ID
   on one line in `/run/secrets/pocket-id-client-id`. Put the exact secret for that
   client in `/run/secrets/pocket-id-client-secret`, with no trailing newline.
   Give the OAuth2 Proxy service account read access to both files. Limit access
   to the secret file to that account and administrators.
2. Remove `client_id` and any `client_secret` or `client_secret_file` entries
   from `oauth2-proxy.cfg`. Remove `OAUTH2_PROXY_CLIENT_ID`,
   `OAUTH2_PROXY_CLIENT_SECRET`, and `OAUTH2_PROXY_CLIENT_SECRET_FILE` from the
   proxy's service environment. Remove any `--client-id`, `--client-secret`,
   or `--client-secret-file` service arguments. Keep `OAUTH2_PROXY_COOKIE_SECRET`
   unchanged.
3. Save this launcher as an executable file and use it as the OAuth2 Proxy start
   command. Adjust the paths to match your deployment.

```sh
#!/bin/sh
set -eu

id_file=/run/secrets/pocket-id-client-id
secret_file=/run/secrets/pocket-id-client-secret

for file in "$id_file" "$secret_file"; do
    if [ ! -f "$file" ] || [ ! -r "$file" ] || [ ! -s "$file" ]; then
        printf 'Expected a readable, nonempty credential file: %s\n' "$file" >&2
        exit 1
    fi
done

client_id=$(cat "$id_file")
case "$client_id" in
    ''|*[[:space:][:cntrl:]]*)
        printf 'Invalid Pocket ID client ID in %s\n' "$id_file" >&2
        exit 1
        ;;
esac

unset OAUTH2_PROXY_CLIENT_SECRET
export OAUTH2_PROXY_CLIENT_ID="$client_id"
exec oauth2-proxy --config=/path/to/oauth2-proxy.cfg \
    --client-secret-file="$secret_file" "$@"
```

Run the launcher with `--config-test` as the proxy service account. Use the same
service environment as normal startup, including `OAUTH2_PROXY_COOKIE_SECRET`.
To verify that Pocket ID accepts the credentials, start the proxy without
`--config-test` and [sign in](#sign-in-again-or-sign-out) from a fresh browser
session.

##### Replace the client credentials

Schedule a maintenance window. Nginx cannot authorize new board requests while
OAuth2 Proxy is stopped. Regenerating the secret for the current client also
prevents new sign-ins until OAuth2 Proxy uses the new secret.

1. If the client ID changes, configure the replacement client with the same
   callback URL, PKCE, re-authentication, and allowed operator group.
2. Stop OAuth2 Proxy before generating the new secret or replacing either file.
   The launcher reads the ID at startup. OAuth2 Proxy can read the secret file
   during sign-in, so stopping the proxy prevents it from using the old ID with
   the new secret.
3. Generate the new secret in Pocket ID for the client you will use. Replace the
   secret file and, if the client ID changed, the ID file. Keep the file
   permissions unchanged.
4. Start OAuth2 Proxy. Sign in with a passkey from a fresh browser session and
   check that the board loads. You do not need to restart Kontora or reload Nginx.

### Configure Nginx

Use Nginx with the [`http_auth_request_module`](https://nginx.org/en/docs/http/ngx_http_auth_request_module.html). Put the following in a file included from Nginx's `http` block. Replace `100.64.0.10` with the host's address on the operator network. If clients outside that network can route to the address, restrict port `443` to the operator network with a firewall rule. Replace both TLS file paths.

`http2 on;` requires Nginx 1.25.1 or later with the [`http_v2_module`](https://nginx.org/en/docs/http/ngx_http_v2_module.html). HTTP/2 lets multiple tabs share a connection for event streams and API requests. If the directive is unavailable, omit it. Keep `proxy_http_version 1.1` for upstream WebSocket upgrades.

```nginx
map $http_upgrade $kontora_connection {
    default upgrade;
    ''      close;
}

map "$request_method:$http_sec_fetch_mode:$http_sec_fetch_dest:$http_upgrade" $kontora_login_navigation {
    default 0;
    "GET:navigate:document:" 1;
}

server {
    listen 100.64.0.10:443 ssl;
    http2 on;
    server_name kontora.example.com;
    ssl_certificate     /path/to/fullchain.pem;
    ssl_certificate_key /path/to/privkey.pem;
    if ($host != kontora.example.com) { return 421; }

    satisfy all;
    client_max_body_size 10m;
    access_log off;
    error_log /var/log/nginx/kontora-error.log error;

    # Only the headers listed here go to Kontora.
    proxy_pass_request_headers off;
    proxy_set_header Host $http_host;
    proxy_set_header Origin $http_origin;
    proxy_set_header X-Forwarded-Proto https;
    proxy_set_header Sec-Fetch-Site $http_sec_fetch_site;
    proxy_set_header Sec-Fetch-Mode $http_sec_fetch_mode;
    proxy_set_header Sec-Fetch-Dest $http_sec_fetch_dest;
    proxy_set_header Content-Type $http_content_type;
    proxy_set_header X-Kontora-Confirm $http_x_kontora_confirm;
    proxy_set_header X-Kontora-Plugin-Features $http_x_kontora_plugin_features;
    proxy_set_header Accept-Encoding $http_accept_encoding;
    proxy_set_header If-Match $http_if_match;
    proxy_set_header If-None-Match $http_if_none_match;
    proxy_set_header Last-Event-ID $http_last_event_id;
    proxy_set_header Upgrade $http_upgrade;
    proxy_set_header Connection $kontora_connection;
    proxy_set_header Sec-WebSocket-Key $http_sec_websocket_key;
    proxy_set_header Sec-WebSocket-Version $http_sec_websocket_version;
    proxy_set_header Sec-WebSocket-Protocol $http_sec_websocket_protocol;
    proxy_set_header Sec-WebSocket-Extensions $http_sec_websocket_extensions;
    include /etc/nginx/kontora-token.conf;

    proxy_http_version 1.1;
    proxy_intercept_errors off;
    proxy_buffering off;
    proxy_read_timeout 1h;
    proxy_send_timeout 1h;

    location = /health { return 404; }
    location = /signed-out {
        default_type text/plain;
        return 200 "To sign out of Kontora, open /oauth2/sign_out?rd=/signed-out.\n";
    }

    location = /oauth2/auth {
        internal;
        proxy_pass http://127.0.0.1:4180/oauth2/auth;
        proxy_connect_timeout 3s;
        proxy_send_timeout 3s;
        proxy_read_timeout 3s;
        proxy_pass_request_body off;
        proxy_set_header Content-Length "";
        proxy_set_header Host kontora.example.com;
        proxy_set_header X-Forwarded-Proto https;
        proxy_set_header X-Real-IP $remote_addr;
        # Forward the browser's session cookie to OAuth2 Proxy, not to Kontora.
        proxy_set_header Cookie $http_cookie;
    }

    location ~ ^/oauth2/(start|callback|sign_out)$ {
        proxy_pass http://127.0.0.1:4180;
        proxy_set_header Host kontora.example.com;
        proxy_set_header X-Forwarded-Proto https;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header Cookie $http_cookie;
    }

    location = / {
        auth_request /oauth2/auth;
        error_page 401 = @kontora_login;
        proxy_hide_header Set-Cookie;
        proxy_pass http://127.0.0.1:8080$uri;
    }

    location @kontora_login {
        if ($kontora_login_navigation = 0) { return 401; }
        return 302 /oauth2/start?rd=/;
    }

    location / {
        auth_request /oauth2/auth;
        proxy_hide_header Set-Cookie;
        proxy_pass http://127.0.0.1:8080;
    }
}
```

Create `/etc/nginx/kontora-token.conf` through your secret manager. Replace
`REPLACE_WITH_DAEMON_TOKEN` with the same token you supplied in the daemon's
service environment or token file. Restrict the include to the Nginx service
and its administrators.

```nginx
proxy_set_header Authorization "Bearer REPLACE_WITH_DAEMON_TOKEN";
```

Use a random token with a config-safe alphabet such as hex. Do not put the token in URLs, tickets, or YAML. Keep debug logging off and do not share Nginx config dumps. If you enable access logging, omit query strings and credential headers. Do not cache protected responses at the proxy.

Run `nginx -t` before restarting Kontora or reloading Nginx. If the test
passes, restart Kontora and reload Nginx together. If the token changed,
signed-in requests return `401` until both services use the new token.

The `/oauth2/` handlers never forward to Kontora. The proxy redirects only a top-level browser navigation to `/`. Requests to `/api/` and `/ws/` without a session get `401`, even if the request includes the daemon token. The board hostname returns `404` for `/health`.

`satisfy all` keeps other Nginx access rules from substituting for the OAuth2 Proxy session check. The session check has short timeouts so a stalled auth service does not tie up new requests for the stream idle period. Keep `If-Match` in the header list so Kontora can check that activity pages belong to the same run.

The `10m` body limit allows ticket imports and raw Settings saves within Kontora's own limits. To allow [file inputs](configuration.md#file-inputs) up to Kontora's 100 MiB per file, set `client_max_body_size 100m;`. Each file uses a separate request. Nginx returns HTTP 413 for larger requests before they reach Kontora.

The long idle timeouts apply to the board event stream (`/api/events`), the Assistant thread stream (`/api/assistant/threads/{id}/stream`), and both WebSocket routes (`/ws/terminal/{id}` and `/ws/automations/{id}/{n}`). The board stream has no heartbeat, so Nginx closes it after the read timeout if it receives no data. After reloading, open a ticket terminal and an automation terminal in the browser. Confirm each connects and exchanges data.

### Rotate the daemon token

Schedule the restart and Nginx reload together. If Nginx sends a token that
does not match the running daemon, protected requests return `401` even after
Pocket ID sign-in.

1. Replace the token in the daemon's secret file or service environment.
2. Put the same token in the private Nginx include and run `nginx -t`.
3. Restart Kontora and reload Nginx.
4. Update `KONTORA_TOKEN` for CLI, TUI, and CI clients that use it before reconnecting.

### Sign in again or sign out

Open `https://kontora.example.com/` and sign in with a Pocket ID passkey. The proxy session lasts up to one hour and does not refresh. If an expired session causes the board to show its shared-token prompt, open the clean board URL again. Do not enter the daemon token. In a browser that does not send Fetch Metadata headers, open `/oauth2/start?rd=/` to start sign-in.

To sign out, open `https://kontora.example.com/oauth2/sign_out?rd=/signed-out`. OAuth2 Proxy clears its cookie in that browser. It does not sign you out of Pocket ID, revoke a copied cookie, or close streams or terminals that are already open. Removing an operator from the group prevents new sign-ins but does not immediately invalidate an existing session.

If sign-in ends on a Pocket ID access error, check the client's selected group
and the user's membership. If the board shows its token prompt immediately
after sign-in, check that Nginx and the running daemon use the same token.
For upstream `403` responses, check `web.allowed_hosts` and the forwarded
`Host`, `Origin`, and `X-Forwarded-Proto` headers.

### Keep CLI and CI on a separate route

Keep `KONTORA_URL` pointed at a private bearer-authenticated route, not at `https://kontora.example.com/`. For example, forward a local SSH port to the daemon host's `127.0.0.1:8080` and point `KONTORA_URL` at that local port. An internal HTTPS proxy can also forward bearer credentials unchanged over a private network. Do not let the private route become reachable from the browser network.

Set `KONTORA_TOKEN` in the CLI or CI environment to the token the daemon loaded
at startup. On the daemon host, the TUI and local CLI use `KONTORA_TOKEN` when
`web.token` is unset, empty, or a file reference. Neither client reads the
referenced file or needs Pocket ID. Local clients still verify the daemon's
board before enabling actions.

## Bot access

Bot turns and attached automation runs require a running web listener with a
board token. Set `web.token` to a string or file reference, or set
`KONTORA_WEB_TOKEN`. The launcher connects directly to the daemon without
passing the board token to the bot. Keep the listener and its operator
credentials private.

Bot chats default to **Ask**. In **Read** mode they cannot write. In **Auto**
mode they can make supported changes without confirmation, except deletions.
When an action needs approval, the chat shows its exact operation and arguments.
An automation needs its own unattended grant, even if its bot has an Auto chat.

The runtime credential only works with the bot tools. It cannot answer an
approval, edit raw YAML, read operator credentials, or open a writable terminal.
Supported board writes include ticket and automation deletion and workflow
controls. Bot tools cannot grant unattended authority. These restrictions apply
to the provided tools. An automation process still runs with the host and
repository access of its configured launcher; only attach agents you trust.

## Install on a phone

Serve Kontora at `/` on an HTTPS origin that your phone can reach over a trusted private network, such as `https://kontora.example.com/`. Use a certificate your phone trusts. Keep the daemon listener private and configure browser sign-in before installing the app.

If a reverse proxy terminates HTTPS:

- Preserve the original `Host` and browser `Origin` headers. If the daemon does not already accept the HTTPS hostname, add it to `web.allowed_hosts` and restart the daemon.
- Overwrite `X-Forwarded-Proto` with `https`. Native sign-in checks the scheme and always sets `Secure` cookies. Legacy shared-token sign-in uses the scheme to decide whether to set `Secure`.
- Forward WebSocket upgrades for the terminal. Disable proxy buffering for event streams. Set the upstream read timeout for `/api/events` and `/ws/terminal/` to cover expected idle periods. If the proxy has a separate WebSocket idle timeout, set that for the terminal too.
- Omit query strings from proxy logs or redact `token`. The sign-in prompt sends the token in the query string, even if Kontora rejects it.

1. Open the board at the clean HTTPS URL. Never install from a URL containing `?token=`.
2. Install the app:
   - On iPhone, open Safari's Share menu and select **Add to Home Screen**. Keep **Open as Web App** enabled if Safari shows it, then tap **Add**.
   - On Android, open Chrome's **More** menu, tap **Install and create shortcut**, then tap **Install**. If Chrome shows **Install app** directly, choose it. Do not choose **Create shortcut**. A shortcut opens the board in Chrome instead of a standalone window.
3. Open Kontora from the home screen. In native Pocket ID mode, select **Sign in with Pocket ID** if prompted. With OAuth2 Proxy, sign in through the proxy. In legacy shared-token mode, enter the token if prompted. If the token is valid, Kontora sets a cookie and redirects to a URL without the token. If Kontora rejects the token, it stays in the URL. Reopen the clean URL before sharing the board link.

The installed app needs a connection to the daemon. It does not work offline.

Tap **Refresh** in Tickets to load the latest tickets. Kontora tries to refresh when the network returns or after at least 15 seconds in the background. Kontora keeps your filters unless the selected status or folder no longer exists.

If the read fails, Kontora keeps the last loaded tickets and shows **Retry**. Cached tickets from an unavailable folder stay read-only.

Ticket refresh does not reconnect the terminal. If the terminal disconnects, tap **retry connection** once your phone can reach Kontora again.

## Troubleshooting

| Symptom | Check |
|---------|-------|
| Connection refused | Confirm the daemon is running and its address, port, and firewall permit the connection. |
| `401 Unauthorized` | In a browser, sign in again if the session expired or the daemon restarted. With native Pocket ID, connect CLI clients over loopback with a loopback `Host`. If the daemon uses a token, check the client token and restart the daemon after any change to the daemon token. |
| `403 Forbidden` | Check `web.allowed_hosts` and the forwarded `Host` and `Origin` headers. In native Pocket ID mode, check that the board URL matches the configured HTTPS hostname exactly. |
| Ticket path not found | Use a repository path on the daemon host or inside its container. |

The daemon serves plain HTTP. A bearer token sent over unencrypted HTTP can be read by anyone observing that traffic. Use TLS unless your private network already encrypts the connection.
