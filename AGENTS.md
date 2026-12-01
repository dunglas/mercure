# Mercure

Reference implementation of the Mercure protocol.

## Layout

- `/` (root package): the hub, usable as a Go library.
- `caddy/`: the Caddy module and the `mercure` binary (separate `go.mod`).
- `spec/mercure.md`: the protocol specification (Mmark).
- `conformance-tests/`: Playwright suite that checks any hub against the spec.
- `docs/`: user documentation. `ui/`: debugger UI sources bundled into `public/vendor/`.

## Build Tags

Always pass these build tags when building, testing or linting, unless explicitly asked not to:
`deprecated_transport,deprecated_topic,deprecated_claim,nobadger,nomysql,nopgx`

```console
go test -tags "deprecated_transport,deprecated_topic,deprecated_claim,nobadger,nomysql,nopgx" ./...
```

CI also runs the suite with `deprecated_transport,nobadger,nomysql,nopgx` to cover the `!deprecated_topic` and `!deprecated_claim` variants. Run it too when touching those files.

The Caddy module is a separate module: run its tests from `caddy/` with the same tags.

## Tests

### Spec behavior goes in the conformance suite

Test behavior the spec defines in `conformance-tests/` instead of in Go whenever a black-box client can observe it. Every Mercure implementation can run that suite.

A conformance test must stay implementation-agnostic:

- Talk to the hub over HTTP only, through the endpoints the spec defines.
- Assert what the spec mandates (status codes, headers, event delivery, topic matching, authorization), never Go-specific error messages, logs or configuration.
- Gate optional or implementation-defined behavior behind an environment variable, as `CUSTOM_ID` does.
- Reuse the bundled development token, or sign a new one with the same development key, issuer and audience.

Update the coverage section of `docs/ecosystem/conformance-tests.md` when the suite covers a new area.

### Go tests

Never delete or migrate existing Go tests that still cover something relevant. Write a Go test, alongside a conformance test when both apply, only for what the suite cannot cover:

- Internals the HTTP API cannot observe: transports, history storage, matcher caching, subscriber bookkeeping.
- Hub configuration, options and the Caddy directives.
- Concurrency, races and deadlocks (`go test -race`, see `tests/use-go-deadlock.sh`).
- Error paths and edge cases a black-box client cannot trigger reliably.
- Behavior this hub adds beyond the spec.

### Running the conformance suite

Start a playground hub on `https://localhost` as the "Start Mercure" step of `.github/workflows/ci.yml` does, then follow `docs/ecosystem/conformance-tests.md`:

```console
cd conformance-tests
npm ci
npx playwright install
npx playwright test
```

## Lint

```console
golangci-lint run
cd caddy && golangci-lint run --config ../.golangci.yml
```

## Conventions

- Go identifiers use camelCase. snake_case appears only in JSON tags.
- Files selected by a build tag are named `feature_tag.go`, with a `_notdeprecated` counterpart when needed (`matcher_deprecated.go`, `matcher_notdeprecated.go`).
- Commit messages follow [Conventional Commits](https://www.conventionalcommits.org/) with the types listed in `CONTRIBUTING.md`.
