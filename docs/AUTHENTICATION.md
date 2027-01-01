# Human and agent authentication

`RCP_AUTH_MODE=local` preserves the trusted local installation and its optional
legacy `RC_TOKEN`. Public installations can use `RCP_AUTH_MODE=oidc` or
`RCP_AUTH_MODE=builtin`. Both protected modes fail startup when configuration is
missing and ignore the legacy shared token. They protect both HTTP API and MCP;
static login assets and health endpoints remain publicly reachable.

All domains, realm/client identities, role names, storage paths and secrets are
operator configuration. No organization-specific identity service is compiled
into the application.

| Environment variable | Meaning |
| --- | --- |
| `RCP_AUTH_MODE` | `local`, `oidc` or `builtin`; omitted defaults to local only when public/OIDC settings are absent |
| `RCP_PUBLIC_URL` | Exact HTTPS public origin, without a path, query or fragment |
| `RCP_OIDC_ISSUER_URL` | Exact HTTPS issuer, including realm path when applicable |
| `RCP_OIDC_CLIENT_ID` | Dedicated OIDC client audience |
| `RCP_OIDC_CLIENT_SECRET` | Confidential client secret when required by the provider |
| `RCP_OIDC_SCOPES` | Space-separated scopes; default `openid profile email`. `openid` is required. Names are printable ASCII without quotes or backslashes and cannot repeat. Rejected in builtin mode |
| `RCP_OIDC_ROLES_CLAIM` | Claim name or dot-separated path; default `realm_access.roles`. The whole name is tried first, then the path |
| `RCP_OIDC_ALLOWED_ROLES` | Comma-separated allowed membership roles |
| `RCP_OIDC_ADMIN_ROLES` | Comma-separated instance administrator roles |
| `RCP_AUTH_PRODUCTS` | Comma-separated product grants for admitted humans; default `*` |
| `RCP_AUTH_ENCRYPTION_KEY` | Base64 encoding of exactly 32 random bytes, supplied from a secret backend |
| `DATABASE_URL` | PostgreSQL connection; authentication uses its own private table |
| `RCP_AUTH_FILE` | Separate SQLite authentication file when PostgreSQL is absent; required in that mode |
| `RCP_AUTH_SESSION_TTL` | Human session lifetime, default `8h`, bounded to `1m`–`24h` |
| `RCP_AUTH_OWNER_MAX_IDLE` | OIDC agent-owner sign-in limit; default `720h`, `0` disables it, otherwise `24h`–`8760h`. Rejected in builtin mode |
| `RCP_AUTH_BOOTSTRAP_TOKEN` | Required initial administrator token in builtin mode (at least 32 characters); optional service bootstrap credential in OIDC mode |

### Builtin token login

Builtin mode requires `RCP_PUBLIC_URL` (HTTPS origin), `RCP_AUTH_BOOTSTRAP_TOKEN`,
`RCP_AUTH_ENCRYPTION_KEY`, and `DATABASE_URL` or a separate `RCP_AUTH_FILE`.
OIDC variables are rejected. Open `/auth/login` and sign in with the bootstrap
token; it creates the instance owner’s human administrator browser session with
`products: ["*"]`, regardless of `RCP_AUTH_PRODUCTS`. `RCP_AUTH_PRODUCTS` remains
the default product scope for newly created users when no products are supplied.
In the account dialog, “Create API key” issues an agent key (`sign_in=false`) for Bearer API/MCP access
only. Administrators can issue a personal sign-in key for a user (`sign_in=true`);
only these keys can open a human browser session through `/auth/login`. Device-flow
credentials are always agent-only. Keys are shown once and can be revoked from the
same dialog; revoking a sign-in key also deletes its browser sessions.
`release-control login`
device enrollment remains available after browser sign-in.

For the identity provider, enable the authorization-code flow for a dedicated client and allow
only the exact redirect URI `${RCP_PUBLIC_URL}/auth/callback`. Publish the role
claim in ID tokens. Configure the issuer to require PKCE S256 as defense in
depth. At least one membership/admin role must be configured. A valid signed ID
token without an allowed role does not admit the user. Client roles may use a
claim path such as `resource_access.rcp.roles`. A claim name that contains `/` or
`:` (for example a URL) is read as one top-level name instead. There is no fallback
between the two. A single string role counts.
Name and email are optional and do not affect admission or authorization.

`GET /auth/login` initiates authorization code + PKCE S256 with a random browser
state cookie and nonce. The callback verifies the issuer, signature, audience,
expiry, nonce, one-use state and browser binding through `coreos/go-oidc` and
`oauth2`. The redirect URI always comes from configuration, never request headers.
A return location is limited to same-origin paths. The verified ID token supplies
the first non-empty `name` or `preferred_username` and `email`. If either is
missing and the provider publishes UserInfo, the callback asks UserInfo once with
the access token. Its subject must match the verified ID token; failure or a
different subject is ignored. UserInfo has its own five-second limit. Names and
email are trimmed, limited to 200 valid UTF-8 characters, and contain only
printable characters and plain spaces. Roles, admission and person ID always come from the
ID token. Provider access/refresh tokens are never persisted, logged or used as
agent credentials.

Human sessions use random opaque `__Host-rcp_session` cookies with Secure,
HttpOnly, Path=/ and SameSite=Lax. Session verifiers are SHA-256 hashes. Mutation
requests require the configured exact Origin or (when Origin is absent) the
session-bound `X-CSRF-Token` returned by `GET /auth/me`. A foreign Origin is
rejected even if the token is supplied. Approval forms carry a hidden CSRF token.
Logout deletes only the human session. The service stores a person record and
reads it on every request, so local disablement and permission or product changes
take effect immediately for sessions and agents. A role removed at the provider
is seen at the next sign-in; that sign-in revokes the person's current access.
An administrator can disable the person immediately, without waiting for a
provider event. Sessions still expire within the configured TTL. This
implementation does not subscribe to provider back-channel logout.

`GET /auth/me` returns `{auth_mode, principal, csrf_token?}` and a signed-in
human's `name` and `email` (not for an agent). A principal includes
`id`, `kind`, `role`, `products` and `permissions`. Human IDs are deterministic,
keyed pseudonyms of issuer + subject, rather than email, name or caller labels.
Human permissions are read/write/deploy; configured administrators additionally
receive admin permission. In OIDC mode, people without an explicit product
assignment follow the current `RCP_AUTH_PRODUCTS`; an assigned empty list grants
no products. Builtin users always have an explicit assignment, including users
upgraded from version 1. Creating a builtin user without `products` uses
`RCP_AUTH_PRODUCTS`; an explicit `[]` gives none. The application enforces product
and action policies and derives audit actors from this identity. Production approval requires a
human principal. A service bootstrap principal has the explicit identity
`service/bootstrap`; it cannot approve device enrollment or act as a human.

Administrators may change a person's explicit Products with
`POST /auth/users/products` and `{"id":"human/…","products":["product-id"]}`.
The array is the exact assignment: `[]` grants no Products. In OIDC mode,
`{"id":"human/…","use_default":true}` removes the assignment so the person
follows the current `RCP_AUTH_PRODUCTS`. Builtin mode does not accept this option.
The administrator must currently cover the person's existing effective Products
and the proposed Products, or the configured default when removing an assignment;
an empty list is always covered. A person cannot change themself. Sessions and agents use the new
intersection on the next request. An agent's narrower original Products remain
narrower when the owner's Products are restored. Device code requests may name a
Product outside the configured default; approval checks the person's current
Products.

## Independent agent enrollment

1. POST `/auth/device/code` with JSON
   `{"name":"workstation agent","scope":"read write","products":["product-id"]}`.
   Scope accepts only read/write/deploy. Omitted scope defaults to read/write;
   omitted products use configured product grants.
2. Display the returned `user_code` and `verification_uri_complete` to the human.
   The response includes `device_code`, `verification_uri`, `expires_in` and
   `interval`. Codes expire after 10 minutes; initial polling interval is 5s.
3. The human opens the verification page and logs in. The page displays the exact
   requested permissions, product scope and untrusted agent-supplied name. Only
   explicit, CSRF-protected approval grants the credential. Service and agent
   identities cannot approve. A human cannot delegate more than their own scope.
4. Poll POST `/auth/device/token` with JSON
   `{"grant_type":"urn:ietf:params:oauth:grant-type:device_code","device_code":"…"}`.
   Wait for `authorization_pending`, increase the interval by 5s on `slow_down`,
   and stop on `expired_token` or `access_denied`.
5. Store the returned `access_token` in private local credential storage and send
   it as `Authorization: Bearer …` to API/MCP. Do not log or commit it.

The token has its own agent identity and is not revoked automatically when a
browser session ends. On every request its rights are intersected with its
owner's current products and permissions. A missing, disabled, or no-access
owner stops the agent. OIDC agents also stop when their owner has not signed in
within `RCP_AUTH_OWNER_MAX_IDLE`. The owner can sign in again to revive the same
key; approving a device code also refreshes that person's sign-in time. Agent
role remains `member`, with admin permission only if both the agent and current
owner have it. The service bootstrap credential is outside this owner limit.
Concurrent/retried redemption of the same approved device code atomically creates
one agent and returns the same token until the original device-code expiry. This
recovers a lost response safely: the server derives the token with HMAC from the
high-entropy device secret and server key, and stores only its hash verifier.
The short human code cannot recover a token. Revocation also disables recovery.
After code expiry, a lost credential requires fresh enrollment and revocation of
the old entry; there is no secret-reveal API. Rotation uses fresh enrollment,
client credential replacement and explicit revocation of the old credential.

GET `/auth/agents` lists metadata for the current human's agents (all agents for
an administrator). POST `/auth/agents/revoke` with `{"id":"agent/…"}` immediately
revokes an owned agent; administrators may revoke any agent. Tokens cannot list
or revoke other tokens. Logout does not revoke agents. The list includes each
agent's owner, whether that owner has signed in since the update, its deadline,
and a status: `active`, `revoked`, `owner_disabled`, `owner_no_access`, or
`owner_sign_in_required`. OIDC responses also include
`owner_max_idle_seconds`; zero means no limit. An administrator also sees
`owner_name` in this private auth response.

The OIDC owner limit defaults to 720 hours (30 days). Set
`RCP_AUTH_OWNER_MAX_IDLE=0` only as an explicit choice to have no sign-in limit:
agents of a person who has left keep working until an administrator disables
that person. Otherwise, use a Go duration from `24h` through `8760h`. A person's agent
deadline is the later of their last sign-in and their idle start, plus the
limit. Starting the limit gives people a fresh full interval. Within the
smaller of seven days or one quarter of the limit before the deadline, MCP
`get_project_context` and `resume` include `agent_access_warning` with the
deadline, owner ID, sign-in URL, and a prompt to ask the owner to sign in before
that deadline.
No warning is added for humans, service principals, or a disabled limit.

`GET /auth/users` lists people for an administrator. In OIDC mode, this requires
a human with both the admin role and permission; agents and service principals
cannot administer people. `POST /auth/users/disable` ends a person's sessions
and stops their agents on their next request. An OIDC administrator cannot
disable themself. `POST /auth/users/enable` clears only disablement; it does not
clear a no-access marker. Person creation (`POST /auth/users`) and key creation
(`POST /auth/keys`) remain builtin-only and return 404 in OIDC mode. The list
includes the effective products, whether they are explicitly assigned, name,
email, last sign-in, no-access time, confirmation,
and agent stop deadline when the limit applies. An OIDC person without a sign-in
since the update is unconfirmed; an agent owner from the old record is retained as
an unconfirmed member until they sign in. Name and email are stored only in the
encrypted private auth record, alongside the person, and email is display-only.
The callback cleans both name and email as described above. A later sign-in
without either value keeps the previous one.
Neither value enters product data, backups, workspace exports, MCP context,
agent warnings, `/api` answers, events, logs, errors or 401 text.

`POST /auth/names` accepts 1–200 `ids` from a human session and returns a
`names` map for named people and agents, including authors whose Products were
later reduced or who were disabled. An agent entry includes its
owner ID and owner name; unknown IDs and unnamed people are omitted. Email is
never returned. Agents and service principals cannot call it. The page uses
these names only to label authors and owners, leaving IDs in stored records.

For protected API and authenticated `/auth/` routes, `Wrap` returns a 401 for
missing, unknown, or dead credentials with `login_command` and a plain message showing
`release-control login --url <RCP_PUBLIC_URL>`. OIDC callback failures keep
their specific `invalid_code` or `invalid_identity` error codes; builtin token
login failures return the HTML sign-in form with `Invalid token.`. If a presented key
matches a stored verifier, its response may include `reason`: `agent_revoked`,
`owner_disabled`, `owner_no_access`, or `owner_sign_in_required`. For an OIDC
callback request accepting HTML, a failed sign-in shows a small page with the
same status, a safe explanation, a sign-in link, and the error code. Other
clients receive JSON. The last reason
also includes `sign_in_url` and explains that the owner's sign-in revives the
same key. Missing, malformed, unknown, and incorrect agent keys on protected
requests, and dead sessions, share the general answer without a reason.

## Update to record version 2 and return to the old version

Stop the old server and take a private-auth copy immediately before starting
the new version. Keep the same `RCP_AUTH_ENCRYPTION_KEY`. Startup upgrades the
encrypted authentication record from version 1 to version 2 in one store
update. Agents, devices, and people are retained. Builtin browser sessions are
converted to person IDs; OIDC browser sessions are removed once, so people
must sign in again. A version 1 program refuses the upgraded record with
`invalid auth state schema`. During a rolling update, old replicas answer 503
until they are stopped or replaced. Do not switch a builtin installation to
OIDC yet; linking its old users to provider people comes in a later update.

For PostgreSQL, with the old server stopped, copy the private table right
before the update:

```sql
CREATE TABLE rcp_auth_private_before_v2 AS TABLE rcp_auth_private;
```

To return, stop all new replicas, then run:

```sql
BEGIN;
DELETE FROM rcp_auth_private;
INSERT INTO rcp_auth_private SELECT * FROM rcp_auth_private_before_v2;
COMMIT;
```

Start the old image with the same encryption key.

For SQLite, stop the server and copy `RCP_AUTH_FILE` immediately before the
update. Copy its `-wal` file too if it exists. To return, stop the new server,
delete the current file together with its `-wal` and `-shm` files, put the
saved file and saved `-wal` copy back, and start the old program with the same
encryption key.

Returning loses every auth change since the copy. New agents must be connected
again and people must sign in again. Keys revoked after the copy and people
disabled after the copy become active again and must be revoked or disabled
again. The old version again does not check agent owners. The copy contains
encrypted credentials; delete it when no longer needed.

## Private persistence and operation

Authentication state is excluded from `domain.State`, public snapshots, MCP
context, domain backups and configuration exports. PostgreSQL stores one
transactionally locked AES-256-GCM encrypted payload in `rcp_auth_private`.
SQLite uses a distinct `RCP_AUTH_FILE` with transactional updates and creates it
with mode 0600 on Unix. Use a different file from the domain store. The record contains token
hashes, pseudonymous ownership, encrypted metadata, encrypted short-lived PKCE
flows, device grants and sessions. Each write uses a fresh random GCM nonce and
authenticated associated data. Authenticated read failures fail
closed; a wrong encryption key prevents startup.

Back up the private authentication table/file separately together with the
external encryption secret. Moving only a domain backup does not migrate users,
sessions or agent credentials. Full database migration preserves the private
table, but the destination must receive the same encryption key. Losing the key
makes the data unrecoverable. Automatic encryption-key rotation is not implemented;
changing it without an explicit decrypt/re-encrypt migration invalidates private
state and changes pseudonymous human identities.

The singleton encrypted record is intended for small control-plane installations;
PostgreSQL row locks serialize auth updates across instances. Device/login entry
points have bounded in-memory per-peer and global rate limits, bounded active
flows and device grants, expiration and bounded polling intervals. Rate limits
are per process and use the direct peer address, not untrusted forwarded headers.
Use gateway limits for distributed abuse protection. Keep replicas on the same
issuer/configuration/encryption key; use PostgreSQL for multiple replicas.

Local tests use a TLS mock OIDC issuer and real signatures to cover issuer,
audience, nonce, state, expiry, role and PKCE rejection, concurrent redemption,
recovery, revocation, logout independence, CSRF and encrypted restart persistence.
`TEST_DATABASE_URL` enables a real PostgreSQL encrypted-store restart test in an
isolated temporary schema. A skipped PostgreSQL test is not database evidence.

## Production runtime reporter credential

`RCP_RUNTIME_REPORTER_TOKEN_FILE` enables a separate bearer credential, read once
at startup. Unset, missing, or empty files disable it; other read errors fail
startup. The token is compared in constant time and authenticates as
`service/prod-runtime-reporter` in both local and OIDC modes. Its only allowed
request is `POST /api/runtime-reports`, and its payload must match an exact
`product_id:environment_id:cluster` entry in `RCP_RUNTIME_REPORTER_SCOPE`. Startup rejects more than one entry
for the single token file. A second cluster requires future per-scope tokens
(out of scope for this version).
Every other path/method with this credential returns 403, including report reads,
MCP, commands, and auth routes. Empty scope grants no writes. Host and origin
checks still apply. Use a distinct token; existing `RC_TOKEN` behavior is
unchanged. Reporter auth does not create an OIDC session or general agent token.
See [production reporter setup](PROD_RUNTIME_REPORTER.md) for secret provisioning,
namespace RBAC, tailnet ACL direction, and the read-only verification tool.

Runtime reporter scope entries must include an exact cluster; startup rejects malformed
entries or entries without a cluster. Other clusters receive HTTP 403. Accepted
reports are separated by at least 20 seconds across the entire product/environment
scope, including configured clusters sharing that scope (HTTP 429 on violation).
Absent workloads expire seven days after the server first observes absence.
Each cluster stores at most 2000 workloads, evicting oldest absent entries first;
reports that still exceed this cap are rejected atomically with HTTP 413.

`GET /api/runtime-reports` and MCP `get_runtime_report` accept `limit` (default
500, maximum 1000) and `cursor`. Pages count workload records (an empty cluster
counts as one item). Follow `pagination.next_cursor` while `has_more` is true,
keeping product, environment and cluster filters unchanged. Pagination is a live
keyset view, not a frozen snapshot; cluster workload counts describe the full
current snapshot, while `workload_records` contains only the current page.
