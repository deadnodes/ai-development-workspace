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
| `RCP_AUTH_EMERGENCY_TOKEN` | Optional OIDC-only emergency browser sign-in token; unset or empty disables the route. At least 32 characters, distinct from the bootstrap token and OIDC client secret |

### Several sign-in providers

`RCP_OIDC_PROVIDERS` lists the providers people can choose from, for example
`entra,keycloak,google`. `/auth/login` then shows one link for each, in this
order; with one name it goes straight there. Each name has its own variables,
`RCP_OIDC_<NAME>_…`. The list replaces the single-provider `RCP_OIDC_*`
variables above: using both, or setting a variable that nothing reads, stops
the start and names the variable. Names are lowercase letters and digits.

| Variable after `RCP_OIDC_<NAME>_` | Meaning |
| --- | --- |
| `KIND` | `entra`, `keycloak`, `google` or `oidc`. The names `entra`, `keycloak` and `google` need no kind; any other name defaults to `oidc` |
| `LABEL` | Text on the sign-in page; must be unique |
| `CLIENT_ID`, `CLIENT_SECRET` | Dedicated client. The secret is required for Entra and Google |
| `SCOPES` | As `RCP_OIDC_SCOPES`. Google needs `email` |
| `TENANT_ID` | Entra only: directory (tenant) ID of one organization. `common`, `organizations` and domain names are refused |
| `ISSUER_URL` | `keycloak` and `oidc` only: exact HTTPS issuer |
| `ROLES_CLAIM` | Not for Google. Default `roles` for Entra, `realm_access.roles` otherwise |
| `ALLOWED_ROLES`, `ADMIN_ROLES` | Not for Google. At least one role |
| `ALLOWED_DOMAINS` | Google only: Workspace domains whose people are admitted |
| `ALLOWED_EMAILS`, `ADMIN_EMAILS` | Google only: full addresses. Administrators come only from `ADMIN_EMAILS` |

Register the exact redirect URI `${RCP_PUBLIC_URL}/auth/callback/<name>` at each
provider. It differs for each provider so that an answer of one cannot be taken
for an answer of another.

**Microsoft Entra ID.** Create a single-tenant app registration with a *Web*
redirect URI and a client secret. Under *App roles* create roles for users, for
example with the values `rcp-user` and `rcp-admin`, and assign people or groups
to them in the enterprise application. Entra then sends the values in `roles`.
RCP never admits by the Entra email, which Microsoft says must not be used for
authorization. `ROLES_CLAIM=groups` with group object IDs also works, but Entra
leaves groups out of the token for a member of more than 200; such a person is
refused. Use kind `oidc` with the issuer and `ROLES_CLAIM=roles` for a national
cloud. The Entra subject belongs to one app registration: changing the client ID
makes everybody a new person in RCP.

**Keycloak.** Use the [Terraform module](../deploy/terraform/keycloak/main.tf)
with `callback_path = "/auth/callback/keycloak"`, or create a confidential client
with the authorization-code flow and add realm roles to the ID token.

**Google.** Create an OAuth client of type *Web application*. Google sends no
roles, so access follows the verified ID token: the Workspace domain (`hd`), or
an exact address that is verified and belongs to Gmail or to a Workspace domain.
An address at another domain is refused even when listed, because Google does
not vouch for its present owner. `gmail.com` is not accepted as a domain.

```sh
RCP_OIDC_PROVIDERS=entra,keycloak,google
RCP_OIDC_ENTRA_TENANT_ID=00000000-0000-0000-0000-000000000000
RCP_OIDC_ENTRA_CLIENT_ID=…
RCP_OIDC_ENTRA_CLIENT_SECRET=…
RCP_OIDC_ENTRA_ALLOWED_ROLES=rcp-user
RCP_OIDC_ENTRA_ADMIN_ROLES=rcp-admin
RCP_OIDC_KEYCLOAK_ISSUER_URL=https://keycloak.example.com/realms/main
RCP_OIDC_KEYCLOAK_CLIENT_ID=release-control
RCP_OIDC_KEYCLOAK_CLIENT_SECRET=…
RCP_OIDC_KEYCLOAK_ALLOWED_ROLES=rcp-user
RCP_OIDC_GOOGLE_CLIENT_ID=….apps.googleusercontent.com
RCP_OIDC_GOOGLE_CLIENT_SECRET=…
RCP_OIDC_GOOGLE_ALLOWED_DOMAINS=example.com
RCP_OIDC_GOOGLE_ADMIN_EMAILS=admin@example.com
```

A person is an issuer plus its subject. The same human at two providers is two
people in RCP with separate agents, and RCP does not join them by email. One
builtin person can be linked to only one of these accounts. Moving the present
single provider into the list keeps its people when the issuer, and for Entra
the client ID, stay the same. People show the provider of their last sign-in.

Removing a provider from the list stops new sign-ins through it. Open sessions
last until they expire and agents until the owner sign-in limit, so disable the
people who must lose access at once.

At startup an unreachable provider is logged and retried when somebody chooses
it, as long as another provider answers. A wrong answer, such as a different
issuer, stops the start.

Devices need nothing extra: `release-control login` opens the same sign-in page,
the person chooses a provider and approves the code, and the device gets its
own key. See [Independent agent enrollment](#independent-agent-enrollment).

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
printable characters and plain spaces. Roles, admission and the provider account
ID always come from the ID token. An administrator may link that account to an
existing builtin person; the effective principal then uses the builtin
person's old ID. Provider access/refresh tokens are never persisted, logged or
used as agent credentials.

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
`id`, `kind`, `role`, `products` and `permissions`. OIDC account IDs are
deterministic, keyed pseudonyms of issuer + subject, rather than email, name or
caller labels. A linked person keeps their builtin ID; linking never changes
stored authorship, keys or Product data.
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
follows the current `RCP_AUTH_PRODUCTS`. For a linked person the choice is
written to both records, so unlinking does not undo it. Builtin mode does not accept this option.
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

GET `/auth/agents` lists metadata for the current human's agents (both stored
owner IDs when linked; all agents for an administrator). POST
`/auth/agents/revoke` with `{"id":"agent/…"}` immediately
revokes an owned agent; administrators may revoke any agent. Tokens cannot list
or revoke other tokens. Logout does not revoke agents. The list includes each
agent's owner, whether that owner has a living signed-in account, its deadline,
and a status: `active`, `revoked`, `owner_disabled`, `owner_no_access`, or
`owner_sign_in_required`. OIDC responses also include
`owner_max_idle_seconds`; zero means no limit. An administrator also sees
`owner_name` in this private auth response.
In OIDC mode an administrator may preview and transfer an unrevoked key without
a living owner using `POST /auth/agents/transfer` with
`{"id":"agent/…","to":"human/…","preview":true}`. The target must have a
living account. Transfer narrows the key to the intersection of its stored
rights and the target's current rights, removes sign-in capability and records
the change. A key with a living owner cannot be transferred.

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
and stops their agents on their next request (both account and builtin records
when linked). An OIDC administrator cannot
disable themself. `POST /auth/users/enable` clears only disablement; it does not
clear a no-access marker. Person creation (`POST /auth/users`) and key creation
(`POST /auth/keys`) remain builtin-only and return 404 in OIDC mode. The list
includes the effective products, whether they are explicitly assigned, name,
email, last sign-in, no-access time, confirmation,
and agent stop deadline when the limit applies. An OIDC person without a sign-in
since the update is unconfirmed; an agent owner from the old record is retained as
an unconfirmed member until they sign in. Name and email are stored only in the
encrypted private auth record, on the OIDC account row, and email is display-only.
For a linked person, current role, permissions, profile and sign-in times come
from the account while an explicit Product assignment comes from the builtin person.
In OIDC mode the list has one row per effective person, with `kind` (`account`
or `builtin`), linked account metadata, link time/actor and `living`. The
`human/admin` row is the builtin administrator and has no OIDC authority until
linked. Administrators can preview or make an exact-ID link with
`POST /auth/people/link` and
`{"account":"human/…","person":"human/…","preview":true}`; set `preview` to
`false` to save.
`POST /auth/people/unlink` with `{"account":"human/…"}` removes the pointer.
Add `"disable":true` to disable the person in the same change. Service agents
stay with the person, also those approved for the account before the link, so
they stop at once.
Preview writes nothing. The private-Product counts in the preview are only
counts and may be unknown if the counting store is unavailable.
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
their specific `invalid_code`, `invalid_identity`, `invalid_scope`,
`access_denied`, or `provider_error` error codes; builtin token
login failures return the HTML sign-in form with `Invalid token.`. If a presented key
matches a stored verifier, its response may include `reason`: `agent_revoked`,
`owner_disabled`, `owner_no_access`, or `owner_sign_in_required`. For an OIDC
callback request accepting HTML, a failed sign-in shows a small page with the
same status, a safe explanation, a sign-in link, and the error code. Other
clients receive JSON. The last reason
also includes `sign_in_url` and explains that the owner's sign-in revives the
same key. Missing, malformed, unknown, and incorrect agent keys on protected
requests, and dead sessions, share the general answer without a reason.

## Service agents

Use a service agent for automation that should continue under an explicitly named
person's responsibility rather than under the administrator who connects it.
Personal agents remain the default. In OIDC mode, an administrator opens the
usual `/auth/device` page for a device code and selects **Service agent**.
They enter a purpose (1–200 characters, with no control characters) and select a living
responsible person by ID. The device-code program and token polling do not
change. JSON approval uses
`{"user_code":"…","service":true,"purpose":"…","responsible":"human/…"}`.
Only a current people administrator may approve a service agent, and both the
administrator and responsible person must currently have all requested
Products and permissions. The responsible person must still be entitled when
the device redeems its key. The approval refreshes the administrator's sign-in
time, not the responsible person's. Creation is recorded as `service_agent`
with IDs only; the purpose and names do not enter the change log.

The responsible person sees the service agent and its purpose in their account
and may revoke its key. On every request the key is limited to that person's
current rights and never receives `admin` or a browser session. Disabling the
person, removing their access, or reaching their sign-in limit stops the key
with the same reason as a personal agent. Signing in again may revive a key
stopped by the sign-in limit. An administrator can preview and hand over a
service agent even while the responsible person is living. The same key then
works for the new living person with the intersection of its former grants and
that person's current rights; later rights increases do not widen it. Handover
never happens automatically when someone is disabled. The account dialog lists
their service agents before confirming disablement so the administrator can
hand them over first.

An OIDC administrator sees service agents in a separate account section with
their purpose, responsible person's ID, Products, and stop state. Their own
personal agent can also receive `get_attention_required` or `/api/attention`
items for stopped or soon-stopping service agents on a Product they share.
Members, service agent callers, and callers with no shared Product receive no
such items. Attention and agent-facing answers use IDs rather than person
names or email.

A service agent does not inherit the responsible person's private Products. A
private Product becomes visible only when that Product explicitly names the
agent's own `agent/…` ID as a member. A person who may change that Product can
add the member. Work assignments and questions continue to identify the
responsible person. A service agent cannot create a private Product or change
a Product's visibility, members, or ownership. A shared Product it creates is
owned by the responsible person.

A service agent takes work of the responsible person but does not speak for
them: RCP trusts a personal agent to relay its owner's chat, and a service agent
has no such chat. It cannot answer questions addressed to the person, relay
decisions, confirm a filled Feature, name a person in `decided_by`, or use the
person's rights as Product owner over the work of others. The answer is 403
`PERSON_REQUIRED`: the person or their personal agent must do it. It can ask
questions, withdraw its own, mark a Feature not reviewed, and close an owner
action with a consistent verification result in its own name. Where the owner set
`idea_promotion` to `agent_allowed`, that setting covers service agents too.

Handover leaves direct private Product
memberships with the agent key; its preview shows their count.

The encrypted auth record becomes version 4 when the first service agent is
approved, even while its device code has not yet been redeemed. Versions 1, 2,
and 3 still open, but a service agent in a lower-version record is refused.
Older programs reject version 4 rather than silently treating the new kind as
personal. **Stop every replica and make a consistent private-auth copy before
approving the first service agent** if a return to an older program may be
needed. Copy both `rcp_auth_private` and `rcp_auth_changes` in PostgreSQL, or
the entire separate SQLite auth file including pending WAL data. A return to
builtin mode with the current program keeps the service agent's no-admin,
no-browser-session, and private Product restrictions.

## Move from builtin to OIDC

1. **Update while still in builtin mode.** Install this program with
   `RCP_AUTH_MODE=builtin` and the existing auth database and encryption key.
   Start it, check `curl --fail "$RCP_PUBLIC_URL/healthz"`, sign in with the
   builtin token, and check `/auth/me`, the People and Keys lists, and a key
   used by an agent. Do not change the identity provider configuration yet.

2. **Stop the service and copy private auth state.** Keep the same
   `RCP_AUTH_ENCRYPTION_KEY` outside the copy. The updated program creates
   `rcp_auth_changes` even in builtin mode. For PostgreSQL, after all server
   replicas have stopped, copy *both* tables in a restricted database/schema:

   ```sh
   psql "$DATABASE_URL" -v ON_ERROR_STOP=1 <<'SQL'
   BEGIN;
   CREATE TABLE rcp_auth_private_before_oidc AS TABLE rcp_auth_private;
   CREATE TABLE rcp_auth_changes_before_oidc AS TABLE rcp_auth_changes;
   COMMIT;
   SQL
   ```

   For SQLite, with the server stopped, make one consistent copy of the entire
   separate auth file (including any pending WAL contents):

   ```sh
   umask 077
   sqlite3 "$RCP_AUTH_FILE" ".backup '${RCP_AUTH_FILE}.before-oidc'"
   ```

   Protect these copies as credentials. A domain database backup alone does
   not contain the private auth record or its change history when auth uses a
   separate SQLite file.

3. **Prepare the provider.** Create a dedicated confidential client using the
   authorization-code flow, exact redirect URI
   `${RCP_PUBLIC_URL}/auth/callback`, and `openid profile email` scopes (or
   configured `RCP_OIDC_SCOPES` containing `openid`). Publish the configured
   role claim in signed ID tokens. Give the administrator role to **exactly**
   the people intended to administer this installation; check the role's
   membership before switching. Configure allowed membership roles as well.
   Before switching, run the scope check in
   [Update to record version 2](#update-to-record-version-2-and-return-to-the-old-version).

4. **Switch configuration and start.** Replace `RCP_AUTH_MODE=builtin` with
   `RCP_AUTH_MODE=oidc`, remove `RCP_AUTH_BOOTSTRAP_TOKEN`, and set
   `RCP_OIDC_ISSUER_URL`, `RCP_OIDC_CLIENT_ID`, the provider's
   `RCP_OIDC_CLIENT_SECRET` when required, `RCP_OIDC_ALLOWED_ROLES`, and
   `RCP_OIDC_ADMIN_ROLES`. Set `RCP_OIDC_ROLES_CLAIM` if the provider uses a
   nondefault claim. Keep `RCP_PUBLIC_URL`, the auth database path/URL and
   `RCP_AUTH_ENCRYPTION_KEY` unchanged. Restart the service and check health.

5. **Expect a change in live access immediately.** Existing builtin browser
   sessions end; users sign in through OIDC. Unlinked builtin people gain no
   OIDC browser access and their old administrator role grants nothing.
   Their agent keys continue with their stored rights except `admin` until the
   owner sign-in limit expires (its clock starts when the limit is enabled).
   Account-owned agent keys also continue in builtin mode if you switch back,
   without `admin`. The bootstrap administrator is virtual in builtin mode;
   OIDC creates a stored `human/admin` member when its unrevoked keys need an
   owner or when an administrator links an account to it.

6. **Have an intended administrator sign in first.** Being first grants no
   administrator rights. Only a role in `RCP_OIDC_ADMIN_ROLES` does, and every
   holder can administer from the first sign-in. Any such administrator can
   link any signed-in account, including their own, to any eligible builtin
   person and then see that person's private Products. Check provider role
   membership before the switch and review the account dialog's Changes list
   (`GET /auth/changes`) afterwards. Link selection uses exact IDs, never a
   matching name or email.

7. **Link the first administrator's account.** In People, preview the exact
   account/person pair, then link the administrator's account either to
   `human/admin` (to take over the builtin bootstrap administrator's keys and
   private Products) or to their own named builtin person (to retain that
   person's ID, assignments, keys and private Products). One account can link
   to only one person. The other builtin ID remains separate: transfer its
   keys that have no living owner, or revoke them; its authored history stays
   under its old ID and remains readable where the Product is visible.
   Linking is a pointer. The person keeps the old ID; existing Product data,
   authorship and agent ownership rows are not rewritten. Private Products
   owned by either ID become visible to that linked person and their agents.

8. **Link everyone else.** Each person signs in once so their provider account
   exists and has current access. An administrator chooses that exact account
   and builtin person, checks the preview (including both sets of keys and
   private Product counts), and saves it. A disabled builtin person stays
   disabled. Linked sessions use the account ID internally, so linking and
   unlinking take effect on the next request without a new sign-in.

   Link people right after their first sign-in, before they create Products or
   start orchestrators under the new account. Keys, rights and private Products
   of both IDs work together after a link, but background waking of an
   orchestrator and membership in one execution group compare stored IDs
   exactly. For work begun under the account before the link, assign the
   Integrations to yourself again and create the group anew; for a private
   Product created there, add the person's old ID as a member.

9. **Resolve keys without a living owner.** A living owner has an account that
   has signed in, has access, is not disabled and is within the sign-in limit. In the account dialog, transfer an
   unrevoked key to a living account/person only after checking its preview,
   the resulting narrowed Products and Permissions, and control of the
   computer holding it. Transfer makes it agent-only and does not widen later
   if the new owner's rights widen. Revoke keys that should not continue.
   Transfers and all revocations appear in Changes with IDs, not names,
   emails or key material.

10. **Return if needed.** Before the first link, the encrypted record remains
    version 2. Stop the OIDC service, set `RCP_AUTH_MODE=builtin`, remove the
    `RCP_OIDC_*` settings and `RCP_AUTH_OWNER_MAX_IDLE` (builtin mode does not
    start with it), restore `RCP_AUTH_BOOTSTRAP_TOKEN`, and start this
    same program with the same key and auth database. No auth records are lost;
    OIDC browser sessions stop working in builtin mode and builtin users sign
    in again. Transfers and revocations already made remain in effect. The
    first link raises the record to version 3, and it never falls back to 2,
    even after unlink. A version 2 program explicitly refuses records whose
    `Version != 2`; this prevents it from dropping links it does not know.
    This program reads versions 1 through 4. Version 4 appears only after the
    first service-agent approval; an older program that knows only versions 2
    and 3 refuses it.

    To run an older program, stop every replica and restore the pre-switch
    copy of *both* PostgreSQL tables:

    ```sh
    psql "$DATABASE_URL" -v ON_ERROR_STOP=1 <<'SQL'
    BEGIN;
    DELETE FROM rcp_auth_changes;
    INSERT INTO rcp_auth_changes SELECT * FROM rcp_auth_changes_before_oidc;
    DELETE FROM rcp_auth_private;
    INSERT INTO rcp_auth_private SELECT * FROM rcp_auth_private_before_oidc;
    COMMIT;
    SQL
    ```

    For SQLite, with the service stopped, restore the whole auth-file copy:

    ```sh
    rm -f "${RCP_AUTH_FILE}-wal" "${RCP_AUTH_FILE}-shm"
    cp -p "${RCP_AUTH_FILE}.before-oidc" "$RCP_AUTH_FILE"
    ```

    Start the older program with its builtin settings and the same encryption
    key. Restore a pre-version-2 copy too if that older program only reads
    version 1. Restoring a copy loses every auth change after it: new keys and
    accounts, links, transfers, revocations, disablements and change-log rows.
    Revoked keys and disabled people from after the copy may become active
    again. Product data is not rolled back by this auth copy; review any
    private Products created during the interval separately.

11. **Correct a wrong link.** Unlink the exact account in People immediately
    and inspect Changes and the keys shown for both IDs. Unlink removes the
    pointer, so each side again sees only its own private Products. The account
    returns to its own Products, except that Products an administrator changed
    while the link existed stay as changed. If the person is disabled, the
    account becomes disabled too; enable it in People when the link was wrong.
    Keys and private Products created after the link stay with the person. The
    person has no account again, so their keys follow step 5. The page shows the
    date until which they work and offers to disable the person in the same
    step. Service agents of the person stop at once; hand them over first if they
    must continue. Revoke or transfer keys as appropriate. Unlink cannot undo any
    access that occurred while the wrong link existed.

## Emergency sign-in

Keep emergency sign-in off in normal operation. When preparing for an identity
provider outage, generate a distinct token with at least 32 random characters
using a cryptographically secure generator. Store it in the installation's
secret store with access limited to the operators who may use it. Do not put the
token in chat, source files, command output, or a public configuration example.
Set `RCP_AUTH_EMERGENCY_TOKEN` only with `RCP_AUTH_MODE=oidc`; its value must
differ from `RCP_AUTH_BOOTSTRAP_TOKEN` and `RCP_OIDC_CLIENT_SECRET`. Without a
value, `/auth/emergency` behaves like an unknown auth route.

Open `/auth/emergency` in a browser and enter the token when an administrator
must stop access while the provider cannot be reached. The form also works if
the provider is healthy; an outage cannot be detected reliably. Each successful
sign-in creates a virtual `human/emergency-admin` browser session for at most
one hour, or less when `RCP_AUTH_SESSION_TTL` is shorter. Requests do not extend
it. The usual secure cookie and CSRF protection apply. This identity is not a
stored person, cannot be linked to a provider account, cannot own a private
Product, and cannot be a living owner of an agent.

The session reads, disables a person, revokes an agent, denies a device code,
and signs out. Everything else is refused. Agents keep working with their own
keys during the outage, so Product work does not need this session. It sees no
private Product content. Like any administrator, it sees private Product IDs in
the lists of people and agents, and the shared repository registry, which names
repositories whose usual Product is private.

Successful sign-ins are recorded in the append-only auth Changes table with
the session end time. Wrong-token refusals are recorded at most once per minute
per server process; admitted wrong attempts each produce a warning log. No
record contains the token. Normal administrators see the entries in Changes
and receive an `EMERGENCY_SIGN_IN` attention item for seven days after each
successful sign-in, up to twenty items. Rate-limited attempts use the existing
response and do not add a Changes row.

With the emergency token configured, an OIDC server may start while provider
discovery is unavailable and logs a warning. With several providers one
reachable provider is enough to start without the token. `/auth/login` retries discovery
on demand, with bounded and spaced attempts; during an outage it returns a
short 503 page linking to `/auth/emergency`. Normal sign-in resumes after
discovery succeeds without restarting the server. A provider that responds
with an issuer mismatch still prevents startup. Without the emergency token,
startup requires successful discovery as usual.

Each failed attempt writes one warning with the kind of failure: `timeout`,
`dns`, `connection`, `certificate`, `http_<code>`, `invalid_document`,
`issuer_mismatch`, `invalid_configuration` or `other`. A refused startup names
the same kind in its error. The reason is never shown on the page, and the
answer of the provider is neither shown nor logged.

If the provider fails after RCP has started, `/auth/login` still redirects to
the provider and shows no link to the emergency sign-in. Operators must know
the address `/auth/emergency` in advance.

To turn emergency sign-in off, remove `RCP_AUTH_EMERGENCY_TOKEN` from the
secret store and restart every server replica. Existing emergency sessions
then fail authentication. Changing the token and restarting likewise ends
sessions made with the old token. Clearing only a browser cookie signs out that
browser, but does not turn the route off for others.

### When every administrator is disabled

An emergency session can disable anybody and enable nobody. First stop the
server, change or remove `RCP_AUTH_EMERGENCY_TOKEN`, and start it again, so that
the emergency session ends. Then use one of two ways.

**Through the provider.** Give the administrator role (`RCP_OIDC_ADMIN_ROLES`) to
an account that is not disabled, for example a new one. Sign in with it, open
the account dialog and enable the others. The mode does not change. An
administrator can enable only people whose Products they have themselves: when
`RCP_AUTH_PRODUCTS` is not `*`, a new account may be unable to enable an
administrator of all Products, and then only the second way remains.

**Through builtin mode**, when the roles at the provider are out of reach:

1. Stop the server and start it with `RCP_AUTH_MODE=builtin`,
   `RCP_AUTH_BOOTSTRAP_TOKEN` and the same auth storage and encryption key.
   Remove the `RCP_OIDC_*` settings and `RCP_AUTH_EMERGENCY_TOKEN`; builtin mode
   refuses them.
2. Sign in with the bootstrap token and open the account dialog.
3. Enable the administrator. Links do not apply in builtin mode, so a linked
   person has two rows, the account and the person: enable both. When the account
   is linked to the builtin administrator, the second row is **Builtin
   administrator**. It is shown only while its record is disabled, and enabling
   is the only change allowed; the change is recorded as `enable`.
4. Stop the server, restore the `oidc` settings and start it. The administrator
   signs in through the provider and enables the others.

The builtin administrator and their ordinary keys work in builtin mode whatever
this record says. Enabling it starts again the service agents for which the
builtin administrator is responsible, already in builtin mode, and after the
return to `oidc` also the ordinary keys. Revoke first what must not come back.

## Auth record versions

There is one current format. The number only makes an older program refuse a
record whose data it would silently drop. It never goes down.

| Version | Raised by | Opened by | Copy needed |
| --- | --- | --- | --- |
| 2 | The first start of a program that keeps people and their current rights | Every program since then; older ones refuse it | Before that first start |
| 3 | The first link of a person to an OIDC account | Programs that know links; a program that knows only version 2 refuses it | Before the first link |
| 4 | The first approved service agent | Programs that know service agents; a program that knows only 2 and 3 refuses it | Before the first approval |

A copy is needed only to return to a program that refuses the newer version.
Until a feature raises the version, the previous program can be started again
without one.

## Update to record version 2 and return to the old version

The new version requests `openid profile email` by default, where the old
version requested only `openid`. Before rollout, test the client's actual
authorization endpoint and registered callback. Set `AUTHORIZATION_ENDPOINT`,
`RCP_OIDC_CLIENT_ID`, and `RCP_PUBLIC_URL` for this client, then run:

```sh
PKCE_VERIFIER=$(openssl rand -base64 32 | tr '+/' '-_' | tr -d '=')
PKCE_CHALLENGE=$(printf '%s' "$PKCE_VERIFIER" | openssl dgst -sha256 -binary | openssl base64 -A | tr '+/' '-_' | tr -d '=')
curl -sS -o /dev/null -w '%{http_code} %{redirect_url}\n' -G \
  --data-urlencode "client_id=$RCP_OIDC_CLIENT_ID" \
  --data-urlencode "redirect_uri=$RCP_PUBLIC_URL/auth/callback" \
  --data-urlencode 'response_type=code' \
  --data-urlencode 'scope=openid profile email' \
  --data-urlencode "state=$(openssl rand -hex 16)" \
  --data-urlencode "code_challenge=$PKCE_CHALLENGE" \
  --data-urlencode 'code_challenge_method=S256' \
  "$AUTHORIZATION_ENDPOINT"
```

This does not follow redirects. A redirect to the callback with
`error=invalid_scope` means those scopes are not allowed. A login page or a
redirect to one means the provider accepted them at this stage. Some providers
check scopes only after sign-in, so the final proof is one real sign-in. Allow
`profile` and `email` for this client, or set `RCP_OIDC_SCOPES=openid`. With
`openid` only, names and emails may be missing; access is unaffected.

Stop the old server and take a private-auth copy immediately before starting
the new version. Keep the same `RCP_AUTH_ENCRYPTION_KEY`. Startup upgrades the
encrypted authentication record from version 1 to version 2 in one store
update. Agents, devices, and people are retained. Builtin browser sessions are
converted to person IDs; OIDC browser sessions are removed once, so people
must sign in again. A version 1 program refuses the upgraded record with
`invalid auth state schema`. During a rolling update, old replicas answer 503
until they are stopped or replaced. For the separate builtin-to-OIDC procedure,
use [Move from builtin to OIDC](#move-from-builtin-to-oidc) after this update.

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
The same auth database also holds append-only `rcp_auth_changes` rows for link,
unlink, transfer and revoke. Each change and its audit row commit in one
transaction. Rows contain IDs and resulting rights where applicable, never
names, email or key material. `GET /auth/changes?before=<id>` returns the
newest 100 rows to administrators, with older rows available by ID cursor.

Back up both authentication tables (or the whole separate SQLite auth file)
together with the external encryption secret. Moving only a domain backup does
not migrate users, sessions or agent credentials. Full database migration preserves the private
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
