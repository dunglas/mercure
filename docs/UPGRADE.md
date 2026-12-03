---
title: "Mercure 1.0 upgrade guide"
description: "Migrate Mercure 0.x to 1.0: topic matchers, OAuth 2.0 tokens, issuer configuration, authorization errors, and subscription events."
---

# Mercure upgrade guide

## 1.2

An `issuer` block without an identifier trusts the hub's own public URL: a token's `iss` must be the origin the client contacted (`https://hub.example.com`) or the full hub URL it uses as `aud`. The official Caddyfile and Docker image use such a block when `MERCURE_TRUSTED_ISSUERS` is unset, instead of trusting `https://localhost`. Tokens carrying `iss: https://localhost` are now rejected unless clients reach the hub at exactly `https://localhost` (not `http://`, another port, or another host). Set `MERCURE_TRUSTED_ISSUERS=https://localhost` to keep accepting them, or mint them with the hub URL as `iss`.

`caddy mercure-token` no longer requires `--iss`: without it, the token's `iss` is the origin of `--aud`, which such a block accepts. When a token's issuer is not trusted, the logged reason lists the issuers the hub trusts for that request.

## 1.1.7

### URL Patterns

URL Patterns are restricted:

- Regexp groups whose cost can grow faster than their length are refused: Unicode classes (`\p{L}`), flags such as `(?i)`, anchors, counted repetitions above 16, ranges such as `\d{2,4}`, and alternations or repetitions nested in a counted repetition. Common groups such as `:id(\d+)`, `:type(news|alerts)` or `([0-9a-f]{8})` still work. Write `\d\d\d?\d?` instead of `\d{2,4}`. See [Topics and matchers](concepts/topics-and-matchers.md) for the accepted syntax, which may change in future releases.
- The URL Patterns of one subscribe request may total 8 KiB: two patterns of the maximum length, or 100 patterns of about 80 bytes.
- The URL Patterns one access token grants for subscribing, and those it grants for publishing, have the same budget each, in authorization details or, in compatibility mode, in the `mercure` claim.
- `caddy mercure-token` refuses `--publish-urlpattern` and `--subscribe-urlpattern` values that the hub would refuse.

A subscribe request carrying a refused pattern, or over the budget, gets a `400`. A token granting one, or over the budget, is rejected with `401`.

History replays test each stored update against every URL Pattern and URI Template of the subscription. A subscription with many of them replays fewer updates: at most 100,000 divided by their number (1,000 updates with 100 URL Patterns), and a `Last-Event-ID` further back is answered as unknown, with `earliest`. Exact matchers do not count.

### Bolt history

The Bolt transport now keeps the last 10,000 updates when `size` is unset, in the `transport bolt` block and in the deprecated `transport_url`. It kept everything before, but the hub only searched and replayed the last 10,000 events, so clients see no difference. Set `size 0` to keep an unlimited history. The first cleanup after the upgrade deletes the older updates in one write transaction, which can take a while on a large file. Bolt files never shrink: compact the file offline with `bbolt compact` to reclaim the space. `NewBoltTransport` still treats a size of 0 as unlimited; library users can pass `mercure.BoltDefaultSize`.

In the Caddy module's Go API, `Bolt.Size` is now a `*uint64`: leave it `nil` for the default, or point it to `0` for an unlimited history.

### Subscriptions

- When subscription events are on, a subscribe request whose percent-encoded matchers add up to more than 16 KiB gets a `400`.
- A `HEAD` request to the subscription endpoint gets the status and event-stream header fields of a `GET`, but opens no subscription. Its response no longer carries `Mercure-Last-Event-ID`, nor `Last-Event-ID` in compatibility mode.
- The content of a `GET` or `HEAD` subscription request now counts against `max_request_body_size`: larger content gets a `413`. The hub reads and discards it before authorizing the request.
- The hub streams subscription API responses (`/.well-known/mercure/subscriptions` and the paths below it) and applies the subscriber timeouts to them: it drops a client that reads nothing for `dispatch_timeout` (5s by default), and any response still being sent after `write_timeout` (600s by default).

### Publishing

The hub rejects with a `400` a publisher-supplied `id` that contains a character other than printable ASCII or starts or ends with a space: such IDs did not come back unchanged in `Last-Event-ID`. Publish an IRI in its URI form (percent-encode non-ASCII characters).

### Embedding the hub

A `ResponseWriter` wrapping the hub's handlers must keep the write deadlines they set through `http.ResponseController`: they end a blocked write by the token's `exp`. `net/http` and Caddy 2.11.8 and later do; Caddy 2.11.7 replaced them.

## 1.1.4

In compatibility mode, a subscribe request may carry `last_event_id` beside 0.x parameters again, as in 1.0 to 1.1.2: 1.1.3 rejected it with a `400`. The hub logs a deprecation notice; switch these clients from `topic` to `match`. Mixing 0.x parameters with `match` or `match_*` still gets a `400`.

## 1.1.3

Compatibility mode now relaxes only what 0.x clients need, and a request can no longer mix 0.x and 1.x behaviors:

- Only tokens carrying a `mercure` claim and no `authorization_details` skip the 1.x checks. Any other token must pass them even with `protocol_version_compatibility` set: `typ: at+jwt`, `exp`, an `aud` matching the hub's resource identifier, and an `iss` matching a configured issuer. When the hub only uses the deprecated top-level `*_jwt`/`*_jwks_url` directives, which define no issuer identifier, `iss` must still be present but may hold any value. A 0.x token with no `mercure` claim at all is now rejected: add `"mercure": {}` to keep it working.
- A token carrying `authorization_details` is rejected in the `authorization` query parameter and the `mercureAuthorization` cookie. Send it in the `Authorization` header or the configured cookie.
- A subscribe request mixing 0.x parameters (`topic`, `lastEventID`, the `Last-Event-ID` query parameter) with 1.x ones (`match`, `match_*`, `last_event_id`) gets a `400`.
- `protocol_version_compatibility 7` no longer lets a token with a publish authorization detail post public updates to topics it isn't granted. Only tokens with a `mercure.publish` claim keep this exemption. Grant the topics, or `*`, in the authorization detail.

## 1.0 (from 0.x)

The 1.0 release aligns the hub with the standards-based specification: two matcher types and an OAuth 2.0 authorization model. It is a **breaking change** for subscribers, publishers, and token issuers.

If you only run the hub and don't author clients or mint tokens, the upgrade is a config change. If you do, plan a synchronized cutover of the hub and the clients that talk to it. A hub built with the `deprecated_topic` and `deprecated_claim` tags can run `protocol_version_compatibility 8` to keep accepting 0.x clients during the transition (see [Compatibility mode](#compatibility-mode)).

### What changed at a glance

| Area                      | 0.x                                                                | 1.0                                                                            |
| ------------------------- | ------------------------------------------------------------------ | ------------------------------------------------------------------------------ |
| Matcher types             | URI Template, string, plus exploratory types                       | `exact` and `urlpattern` only                                                  |
| Subscribe query parameter | `topic=<pattern>` (URI Template or string)                         | `match=<exact>` or `match_urlpattern=<pattern>` (case-sensitive)               |
| Templating language       | URI Templates ([RFC 6570](https://www.rfc-editor.org/rfc/rfc6570)) | URL Patterns ([WHATWG](https://urlpattern.spec.whatwg.org))                    |
| Token                     | bespoke `mercure` JWT claim                                        | OAuth 2.0 access token: `typ: at+jwt`, `iss`, `aud`, `authorization_details`   |
| Authorization             | `mercure.publish` / `mercure.subscribe` string arrays              | `authorization_details` entries with the Mercure `type` URI (see below)        |
| Token in query / cookie   | `authorization` param, `mercureAuthorization` cookie               | `__Secure-mercure_access_token` cookie; no query parameter (RFC 9700)          |
| Auth errors               | `401` / silent drop                                                | RFC 6750: `401 invalid_token`, `403 insufficient_scope`, `400 invalid_request` |
| Subscription event topic  | `/.well-known/mercure/subscriptions/{topic}/{subscriber}`          | `/.well-known/mercure/subscriptions/{match_type}/{match}/{subscriber}`         |
| Reconnection              | `lastEventID` param, `Last-Event-ID` response field                | `last_event_id` param, `Mercure-Last-Event-ID` response field                  |

### Migrate your subscribers

The query parameter changes from `topic=` to `match=` (exact) or `match_urlpattern=` (templated):

```javascript
// Before (0.x)
url.searchParams.append("topic", "https://example.com/books/1");
url.searchParams.append("topic", "https://example.com/books/{id}");

// After (1.0)
url.searchParams.append("match", "https://example.com/books/1");
url.searchParams.append("match_urlpattern", "https://example.com/books/:id");
```

- The exact-match parameter is `match` (explicit spelling: `match_exact`); the templated one is `match_urlpattern`, using [URL Pattern](https://urlpattern.spec.whatwg.org) syntax (`:id`, not `{id}`).
- Parameter names are **case-sensitive**. Any other name under the `match` prefix is rejected with `400`, so typos fail loudly.
- The `URI Template` matcher type is gone; it survives only on a hub built with `deprecated_topic` running `protocol_version_compatibility 7` or `8`. There, a URI Template never matches a topic with `.` or `..` path segments (`%2e` spellings included), because URL Patterns read the same topic with those segments removed; only an identical selector matches it. Rewrite templated topics as URL Patterns and string topics as exact topics.
- The `lastEventID` query parameter is renamed `last_event_id`, and the hub answers with a `Mercure-Last-Event-ID` response field instead of `Last-Event-ID`. `protocol_version_compatibility 8` also accepts `lastEventID` and sends `Last-Event-ID` to requests using `lastEventID` or `topic=`.

### Migrate your tokens

The bespoke `mercure` claim is replaced by a standard OAuth 2.0 [JWT access token](concepts/authorization.md): a `typ: at+jwt` header, an `iss` claim matching one of the hub's trusted issuers, an `aud` claim holding the hub's resource identifier, a required `exp`, and an `authorization_details` array. [RFC 9068](https://www.rfc-editor.org/rfc/rfc9068) also requires issuers to populate `sub`, `client_id`, `iat`, and `jti`.

```jsonc
// Before (0.x): payload
{
  "mercure": {
    "publish": ["*"],
    "subscribe": [
      "https://example.com/users/42",
      "https://example.com/books/{id}",
    ],
  },
}
```

```jsonc
// After (1.0): payload; also set "typ": "at+jwt" in the header
{
  "iss": "https://example.com",
  "aud": "https://hub.example.com/.well-known/mercure",
  "exp": 4102444800,
  "authorization_details": [
    {
      "type": "https://mercure.rocks/authorization-detail",
      "actions": ["publish"],
      "topics": [{ "match": "*" }],
    },
    {
      "type": "https://mercure.rocks/authorization-detail",
      "actions": ["subscribe"],
      "topics": [
        { "match": "https://example.com/users/42" },
        {
          "match": "https://example.com/books/:id",
          "match_type": "urlpattern",
        },
      ],
    },
  ],
}
```

Rules:

- Each entry is `{ "type": "https://mercure.rocks/authorization-detail", "actions": [...], "topics": [...] }`. `actions` is a non-empty subset of `["publish", "subscribe"]`; `topics` is a non-empty array of `{ "match", "match_type"? }` objects (bare strings are rejected).
- `match_type` is **case-sensitive** and defaults to `exact`. The reserved `{ "match": "*" }` matches every topic.
- A `subscribe` entry may carry a `payload`; the old top-level `mercure.payload` is gone. See [subscriber payloads](concepts/authorization.md#subscriber-payloads).
- The claim must be unambiguous JSON: a duplicate object member or invalid UTF-8 rejects the token, rather than the hub picking one of the readings an authorization server may not have validated.
- One invalid Mercure detail rejects the whole token with `401 invalid_token`.

### Migrate token presentation

- The cookie default name changes from `mercureAuthorization` to `__Secure-mercure_access_token` (override with `cookie_name`; use a prefix-less name for plain-HTTP development).
- The `authorization` query parameter is gone and has no replacement: [RFC 9700](https://www.rfc-editor.org/rfc/rfc9700) forbids access tokens in URLs. Browsers that can't set headers use the cookie; everything else (including `fetch()` with a readable stream) uses the `Authorization` header.
- The `Authorization: Bearer` header is unchanged and takes precedence over the cookie.

### Migrate to RFC 6750 errors

Authorization failures now follow [RFC 6750](https://www.rfc-editor.org/rfc/rfc6750):

- No token where one is required -> `401` with a bare `WWW-Authenticate: Bearer` challenge and a `resource_metadata` parameter.
- Invalid token -> `401` `error="invalid_token"`.
- Valid token without a grant for the action on the topic -> `403` `error="insufficient_scope"` (previously `401` or a silent drop).
- Malformed request -> `400` `error="invalid_request"`.

### Migrate the subscription API and events

| Before                                                    | After                                                                  |
| --------------------------------------------------------- | ---------------------------------------------------------------------- |
| `/.well-known/mercure/subscriptions/<topic>/<subscriber>` | `/.well-known/mercure/subscriptions/<match_type>/<match>/<subscriber>` |
| `"topic": "https://..."` in the JSON-LD                   | `"match": "https://..."` and `"match_type": "urlpattern"`              |

`<match_type>`, `<match>`, and `<subscriber>` must be percent-encoded. The `mercure.subscriber` claim is gone: the hub assigns the subscriber identifier. See [Active subscriptions](concepts/active-subscriptions.md).

Subscription documents are now serialised compactly, and `<`, `>` and `&` are no longer escaped as `\u003c`, `\u003e` and `\u0026`. Both forms are the same JSON ([RFC 8259](https://www.rfc-editor.org/rfc/rfc8259) whitespace is insignificant, and the escapes were never required), so any conforming parser is unaffected; only a client string-matching the raw bytes needs updating. A subscription event is now a single `data:` line.

### Find-and-replace checklist

- `?topic=` / `&topic=` in subscriber URLs -> `match=` (or `match_urlpattern=` if templated)
- URI Template syntax in subscribe URLs (`{id}`) -> URL Pattern syntax (`:id`)
- `"mercure": { "publish": [...] }` in issuer code -> `authorization_details` with `actions: ["publish"]`
- `"mercure": { "subscribe": [...] }` -> `authorization_details` with `actions: ["subscribe"]`
- `mercureAuthorization` cookie -> `__Secure-mercure_access_token`; `authorization=` query param -> `Authorization` header or cookie (no query parameter)
- `publisher_jwt` / `subscriber_jwt` / `*_jwks_url` in the Caddyfile -> `issuer <iss> { publisher { jwt ... } subscriber { jwt ... } }` (see [JWT keys move into `issuer` blocks](#jwt-keys-move-into-issuer-blocks))
- Hardcoded `subscriptions/{topic}/{subscriber}` paths -> add the `{match_type}` segment
- `Last-Event-ID` read from a **response** -> `Mercure-Last-Event-ID` (the request header keeps its name; see [Reconnection and history](concepts/reconnection-and-history.md))

- JSON-LD subscription documents (`application/ld+json`, `@context`) -> plain JSON served as `application/json`
- `type` values lowercased: `Subscription` -> `subscription`, `Subscriptions` -> `subscriptions`
- Subscription events now carry the SSE `event: mercure` field (route them with `addEventListener("mercure", ...)`); publishing an update whose `type` is `mercure` is rejected with a `400 Bad Request`

### Hub configuration changes

#### New in 1.0 (nothing to migrate)

`resource_identifier`, `public_urls`, and RFC 9728 discovery have no 0.x equivalent. Configure them when you need a fixed audience, an origin allowlist, or authorization-server discovery.

- The hub derives its public URL, the OAuth 2.0 resource identifier (token `aud`) and the RFC 9728 metadata from each request, so a hub reachable through several public URLs works with no domain configuration. Set `resource_identifier` only to pin one canonical audience shared across every domain. On a catch-all site block (`:443`, no host matcher), add `public_urls <url...>` so a request whose origin is not listed is rejected with `421 Misdirected Request` instead of choosing the derived identity. List the origins the hub itself receives, scheme included: behind a TLS-terminating proxy that is the `http://` form (see [Reverse proxies](deployment/reverse-proxy.md)).

#### JWT keys move into `issuer` blocks

The JWT key directives move into an `issuer <id> { ... }` block that binds the `iss` value your tokens carry to its verification keys. The block is required when JWT auth is enabled in modern mode.

```caddyfile
# Before (0.x)
mercure {
  publisher_jwt {env.MERCURE_PUBLISHER_JWT_KEY} {env.MERCURE_PUBLISHER_JWT_ALG}
  subscriber_jwks_url https://example.com/.well-known/jwks.json
}

# After (1.0)
mercure {
  issuer https://example.com {
    publisher {
      jwt {env.MERCURE_PUBLISHER_JWT_KEY} {env.MERCURE_PUBLISHER_JWT_ALG}
    }
    subscriber {
      jwks_uri https://example.com/.well-known/jwks.json
    }
  }
}
```

- `publisher_jwt <key> [<alg>]` becomes `publisher { jwt <key> [<alg>] }`, and `subscriber_jwt` becomes `subscriber { jwt ... }`.
- `publisher_jwks_url <url>` becomes `publisher { jwks_uri <url> [<alg>...] }` (note `_uri`, after the RFC 8414 member), and likewise for `subscriber_jwks_url`. `jwt` and `jwks_uri` are mutually exclusive within one block.
- The issuer identifier must equal the `iss` claim of your tokens. Omitting `publisher` or `subscriber` rejects that action for the issuer. Add `authorization_server` inside the block to advertise it (see [Discovery](concepts/discovery.md)). Repeat the block to trust several issuers with distinct keys. See [Issuer blocks](deployment/configuration.md#issuer-blocks).
- The official Caddyfile and Docker image keep the `MERCURE_PUBLISHER_JWT_KEY`, `MERCURE_PUBLISHER_JWT_ALG`, `MERCURE_SUBSCRIBER_JWT_KEY` and `MERCURE_SUBSCRIBER_JWT_ALG` variables. The new `MERCURE_TRUSTED_ISSUERS` variable sets the issuer identifier. When unset, the hub trusts its own public URL (see [1.2](#12)): set it to the `iss` your tokens carry when another issuer signs them.
- The pre-1.0 top-level directives `publisher_jwt`, `subscriber_jwt`, `publisher_jwks_url` and `subscriber_jwks_url` still parse but map to a single implicit issuer usable only in compatibility mode. Setting one without `protocol_version_compatibility` is now a configuration error, because that mode also drops the required `exp`, the audience check, the `at+jwt` check and the issuer check for 0.x tokens, and re-accepts the token in the URL query string. Migrate them into an `issuer` block for modern mode, or add `protocol_version_compatibility 8` to accept those trade-offs deliberately.

Key validation is stricter, including for the deprecated directives:

- A PEM-encoded key without an algorithm is a configuration error. 0.x defaulted to `HS256`; set the algorithm explicitly (`RS256`, `ES256`, `EdDSA`, ...). A raw secret still defaults to `HS256`.
- A PEM-encoded key paired with an HMAC algorithm is refused. 0.x used the public key as the HMAC secret, so anyone holding it could forge tokens.
- A JWK Set accepts only asymmetric algorithms by default (`EdDSA`, `ES*`, `RS*`, `PS*`). 0.x accepted any algorithm its keys supported, HMAC included. List the allowed algorithms after the URL to change this (`jwks_uri <url> HS256`). The deprecated `*_jwks_url` directives take no algorithm list, so a JWK Set of HMAC keys needs an `issuer` block.

#### Changed configuration

- The official Caddyfile no longer redacts query parameters from logs or serves `/healthz`; both only mattered for 0.x clients. Restore them if you run [compatibility mode](#compatibility-mode).
- `transport_url` and `MERCURE_TRANSPORT_URL` require the `deprecated_transport` build tag, which official builds still include. Migrate to `transport <name> { ... }`.
- An unrecognized directive inside the `mercure` block is now a configuration error instead of being ignored. A typo previously disabled whatever it was meant to configure, silently, so check your `MERCURE_EXTRA_DIRECTIVES` if the hub refuses to start after the upgrade.
- The `ui` and `demo` directives were renamed. `ui` is now `debugger`: the prod-safe debugger UI, which also moved from `/.well-known/mercure/ui/` to `/.well-known/mercure/debug/`. `demo` is now `playground` (the insecure playground: it additionally mints an all-access token prefilled in the UI, and its echo endpoints moved out of the reserved hub namespace, from `/.well-known/mercure/ui/demo/` to the root `/playground/` path, so the resources they expose are valid, subscribable topics). Because unknown directives now error, rename them in your Caddyfile.
- `playground` now turns on the permissive dev settings it needs on its own: `anonymous`, `subscriptions`, wildcard `cors_origins`/`publish_origins`, and a prefix-less `cookie_name`, unless you set them explicitly. This is INSECURE; never enable `playground` in production.
- The bundled `dev.Caddyfile` was removed. It was only the default `Caddyfile` plus `playground`, so run a development hub with the default config and `MERCURE_EXTRA_DIRECTIVES=playground` (or `debugger` for the prod-safe UI without a token). The Docker image and the Helm chart's `dev: true` value do this for you.

#### Legacy non-Caddy server removed

The standalone non-Caddy server has been removed. Deploy the Caddy-based binary or Docker image and translate your settings to a Caddyfile; see [Installation](getting-started/installation.md). [Compatibility mode](#compatibility-mode) restores selected 0.x protocol behaviors, not the old server.

### Compatibility mode

0.x behaviors are gated behind two build tags, honored only with `protocol_version_compatibility 8`:

- `deprecated_topic`: URI Template selectors in `topic=`, bare-string JWT matcher claims, the `/subscriptions/{topic}` routes. Canonical and alternate topics (repeated `topic=` publish fields) are a modern-mode feature, not gated by this tag; see [Alternate topics](concepts/topics-and-matchers.md#alternate-topics).
- `deprecated_claim`: the legacy `mercure` claim (string and object forms), the `https://mercure.rocks/` namespaced claim, `mercure.payload`, the `authorization` query parameter, the `mercureAuthorization` cookie, and tokens without `typ: at+jwt`, `aud`, `exp` or a matching `iss`. These relaxed checks only apply to tokens carrying a `mercure` claim and no `authorization_details`, and only those tokens are accepted in the `authorization` query parameter and the `mercureAuthorization` cookie.

Enabling it therefore weakens access-token validation, which is why the hub never turns it on by itself.

`protocol_version_compatibility 7` also lets publishers post public updates to topics outside their grants (deprecated). As in 0.13, the token must carry a `mercure.publish` claim, even an empty one; other tokens, including ones with a publish authorization detail, get a `403`.

Official binaries and Docker images ship with both tags, so you can run `protocol_version_compatibility 8` during the migration. A hub built without a tag rejects the corresponding 0.x behavior outright. Custom builds must pass the tags to `go build`.

#### Restore the removed Caddyfile directives

The official Caddyfile dropped two directives that only serve 0.x clients. Add them back to your Caddyfile when running compatibility mode.

0.x clients pass the token in the `authorization` query parameter, so keep it out of logs by restoring the log filter inside the site block:

```caddyfile
log {
  format filter {
    fields {
      request>uri query {
        replace authorization REDACTED
      }
    }
  }
}
```

The deprecated `/healthz` endpoint (superseded by the `/mercure/health/ready` and `/mercure/health/live` admin API endpoints):

```caddyfile
log_skip /healthz
respond /healthz 200
```

### Go API changes

- `canReceive` / `canDispatch` are replaced by the internal authorization-detail grant logic.
- `WithUI` is renamed `WithDebugger`, and `WithDemo` is renamed `WithPlayground`. The playground can prefill an access token via the new `WithPlaygroundTokenFunc` (INSECURE, EXPERIMENTAL).
- `NewHub` no longer requires a resource identifier: it derives the identity from each request, resolving the origin from `NewRequestOriginContext` when an embedding server sets it, else from the request's scheme and `Host`. `WithResourceIdentifier` still pins one static value; a value ending in `/.well-known/mercure` also sets the URL Pattern base. `WithPublicURLs` restricts the hub to an allowlist of public URLs (scheme and host), returning `421` for an unlisted origin.

---

## Historical changes (0.x)

The entries below describe earlier upgrades. They are kept for users migrating across multiple major versions.

### Mercure 0.21 upgrade notes

When Mercure is compiled manually or used as a Go library, deprecated features are no longer included by default.

To re-enable deprecated transports, pass the `deprecated_transport` build tag when compiling Mercure:

```console
go build -tags deprecated_transport
```

Official binaries and Docker images still include deprecated features.

### Mercure 0.17 upgrade notes

The `MERCURE_TRANSPORT_URL` environment variable and the `transport_url` directive were deprecated in favor of the `transport` directive.

Before:

```caddyfile
transport_url bolt://mercure.db?cleanup_frequency=0.2
```

After:

```caddyfile
transport bolt {
  path mercure.db
  cleanup_frequency 0.2
}
```

To configure the transport via an environment variable, append the directive to `MERCURE_EXTRA_DIRECTIVES`. Avoid putting credentials there; use `{env.MY_VAR}` placeholders in a custom Caddyfile instead.

### Mercure 0.16.2 upgrade notes

`Caddyfile.dev` was renamed to `dev.Caddyfile` to match Caddy best practices.

### Mercure 0.14.4 upgrade notes

This release moved to Caddy 2.6, which removed single-hyphen long-form flags. Use `--config` instead of `-config`.

### Mercure 0.14.3 upgrade notes

The Prometheus metric `mercure_subscribers` was renamed `mercure_subscribers_connected` for better interoperability with Datadog and others.

### Mercure 0.14.1 upgrade notes

The default development key changed from `!ChangeMe!` to `!ChangeThisMercureHubJWTSecretKey!` to satisfy the spec's 256-bit minimum.

### Mercure 0.14 upgrade notes

The `Last-Event-ID` query parameter was renamed `lastEventID`. Update your clients.

Publishing public updates in topics not listed in `mercure.publish` was removed; use `["*"]` to keep the old behavior.

`protocol_version_compatibility 7` was added to ease the transition. The hub still accepts `7` and `8`; use `8` for the latest 0.x behavior during migration.

### Mercure 0.13 upgrade notes

The `DEBUG` environment variable was removed. Set `GLOBAL_OPTIONS=debug` instead.

### Mercure 0.11 upgrade notes

The hub became a Caddy module. Standalone binaries are now custom Caddy builds. The legacy server stayed available with a `legacy` build prefix until 1.0.

Before switching, [migrate your configuration](deployment/configuration.md).

### Mercure 0.10 upgrade notes

The protocol changed substantially. Highlights:

- Targets are gone, replaced by topic selectors. Mark updates `private` and check the `mercure.publish` / `mercure.subscribe` claims.
- Subscription JSON-LD: `"@type": "https://mercure.rocks/Subscription"` -> `"type": "Subscription"`.
- `dispatch_subscriptions` -> `subscriptions`.
- `subscriptions_include_ip` removed; use `mercure.payload`.
- IDs are now URNs (`urn:uuid:...`).
- `*` as a topic became reserved.

### Mercure 0.8 upgrade notes

- Hub URL changed from `/hub` to `/.well-known/mercure`.
- `HISTORY_CLEANUP_FREQUENCY`, `HISTORY_SIZE`, `DB_PATH` collapsed into `TRANSPORT_URL`.
- `ACME_HOSTS`, `CORS_ALLOWED_ORIGINS`, `PUBLISH_ALLOWED_ORIGINS` switched to space-separated values.
- The Go library's public API was rewritten.
