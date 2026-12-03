// Copyright (c) Kévin Dunglas <kevin@dunglas.dev>, https://mercure.rocks
// Licensed under AGPL-3.0-only with the Mercure Library Exception, see COPYRIGHT.

// Package mercure helps implement the Mercure protocol (https://mercure.rocks) in Go projects.
// It provides an implementation of a Mercure hub as an HTTP handler.
package mercure

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	DefaultWriteTimeout    = 600 * time.Second
	DefaultDispatchTimeout = 5 * time.Second
	DefaultHeartbeat       = 40 * time.Second

	// DefaultMaxRequestBodySize bounds the publish and QUERY subscribe request
	// bodies; larger requests are rejected with a 413 as the protocol requires.
	DefaultMaxRequestBodySize int64 = 1 << 20 // 1 MiB
)

// ErrUnsupportedProtocolVersion is returned when the version passed is unsupported.
var ErrUnsupportedProtocolVersion = errors.New("compatibility mode only supports protocol versions 7 and 8")

// ErrInvalidResourceIdentifier is returned when the configured resource
// identifier is not an RFC 9728 protected resource identifier: an absolute
// URL without a fragment component.
var ErrInvalidResourceIdentifier = errors.New("the resource identifier must be an absolute URL without a fragment (RFC 9728)")

// ErrInvalidPublicURL is returned when a public URL in the allowlist is not an
// absolute URL with a scheme and a host.
var ErrInvalidPublicURL = errors.New("a public URL must be an absolute URL with a scheme and a host")

// ErrMissingIssuerIdentifier is returned when an issuer is configured in modern
// mode with an empty identifier: the token iss claim is matched against it, so
// it must be set.
var ErrMissingIssuerIdentifier = errors.New("an issuer identifier is required in modern mode")

// ErrInvalidSelfIssuer is returned when a self issuer sets an identifier or
// claims to be an authorization server.
var ErrInvalidSelfIssuer = errors.New("a self issuer takes no identifier and cannot be an authorization server")

// ErrDuplicateIssuer is returned when the same issuer identifier is configured
// more than once.
var ErrDuplicateIssuer = errors.New("duplicate issuer identifier")

// ErrIssuerMissingKey is returned when an issuer has no verifier for either
// role, so no token could ever be verified for it.
var ErrIssuerMissingKey = errors.New("an issuer must configure a publisher or subscriber verifier")

// ErrMissingAlgorithm is returned when a Static verifier is configured without
// a signing algorithm.
var ErrMissingAlgorithm = errors.New("a Static verifier requires a signing algorithm")

// ErrMissingKey is returned when a Static verifier has no key material: an HMAC
// algorithm accepts a zero-length secret, so every token would verify.
var ErrMissingKey = errors.New("a Static verifier requires a key")

// ErrPEMKeyHMACAlgorithm is returned when a Static verifier pairs a PEM key with
// an HMAC algorithm, which would make the public key the shared secret.
var ErrPEMKeyHMACAlgorithm = errors.New("a PEM-encoded key must not be used with an HMAC algorithm")

// ErrSpanningPublishOrigin is returned when a wildcard publish origin matches origins
// outside one registrable domain, which would let unrelated sites publish with the
// victim's cookie.
var ErrSpanningPublishOrigin = errors.New(`a wildcard publish origin must stay within one registrable domain, such as "https://*.example.com"`)

// ErrNegativeDrainTimeout is returned when the drain timeout is negative.
var ErrNegativeDrainTimeout = errors.New("the drain timeout must not be negative")

// schemeHTTPS is the URL scheme required by RFC 9728 resource identifiers.
const schemeHTTPS = "https"

// defaultJWTAlgorithms is the signature-algorithm allowlist applied, in every
// mode, when a JWT key function is configured without an explicit list (the
// JWKS path). It contains only asymmetric algorithms: allowing an HMAC
// algorithm next to public keys would enable algorithm-confusion attacks.
//
//nolint:gochecknoglobals
var defaultJWTAlgorithms = []string{"EdDSA", "ES256", "ES384", "ES512", "RS256", "RS384", "RS512", "PS256", "PS384", "PS512"}

// Option instances allow to configure the library.
type Option func(o *opt) error

// WithAnonymous allows subscribers with no valid JWT.
func WithAnonymous() Option {
	return func(o *opt) error {
		o.anonymous = true

		return nil
	}
}

// WithDebug enables the debug mode.
func WithDebug() Option {
	return func(o *opt) error {
		o.debug = true

		return nil
	}
}

func WithDebugger() Option {
	return func(o *opt) error {
		o.debugger = true

		return nil
	}
}

// WithPlayground enables the playground.
func WithPlayground() Option {
	return func(o *opt) error {
		o.playground = true
		o.debugger = true

		return nil
	}
}

// WithPlaygroundTokenFunc sets the callback the playground UI uses to prefill an
// access token, exposed at .well-known/mercure/debug/playground-token. The callback
// receives the request's resource identifier (the token's aud claim, derived per
// request so the token is valid on whatever public URL the playground answers on).
// It has no effect unless the playground is also enabled (see WithPlayground).
//
// INSECURE: it hands every visitor an all-access token (publish and subscribe on
// every topic) signed with the hub's key, so only ever configure it on a throwaway
// playground hub. The Caddy module wires it automatically for a `playground` hub
// that has a symmetric signing key.
//
// EXPERIMENTAL. Not covered by the backward compatibility promise.
func WithPlaygroundTokenFunc(f func(resourceIdentifier string) (string, error)) Option {
	return func(o *opt) error {
		o.playgroundTokenFunc = f

		return nil
	}
}

// WithMetrics enables collection of Prometheus metrics.
func WithMetrics(m Metrics) Option {
	return func(o *opt) error {
		o.metrics = m

		return nil
	}
}

// WithSubscriptions allows to dispatch updates when subscriptions are created or terminated.
func WithSubscriptions() Option {
	return func(o *opt) error {
		o.subscriptions = true

		return nil
	}
}

// WithLogger sets the logger to use.
func WithLogger(logger *slog.Logger) Option {
	return func(o *opt) error {
		o.logger = logger

		return nil
	}
}

// WithWriteTimeout sets maximum duration before closing the connection, defaults to 600s, set to 0 to disable.
func WithWriteTimeout(timeout time.Duration) Option {
	return func(o *opt) error {
		o.writeTimeout = timeout

		return nil
	}
}

// WithDrainTimeout sets the maximum duration of the drain started by Drain, defaults to 0 (disabled).
func WithDrainTimeout(timeout time.Duration) Option {
	return func(o *opt) error {
		if timeout < 0 {
			return ErrNegativeDrainTimeout
		}

		o.drainTimeout = timeout

		return nil
	}
}

// WithDispatchTimeout sets maximum dispatch duration of an update.
func WithDispatchTimeout(timeout time.Duration) Option {
	return func(o *opt) error {
		o.dispatchTimeout = timeout

		return nil
	}
}

// WithHeartbeat sets the frequency of the SSE keep-alive comments, defaults
// to 40s, set to 0 to disable.
func WithHeartbeat(interval time.Duration) Option {
	return func(o *opt) error {
		o.heartbeat = interval

		return nil
	}
}

// WithMaxRequestBodySize bounds the size, in bytes, of publish and
// subscribe request bodies; larger requests are rejected with a 413 status
// code. Defaults to DefaultMaxRequestBodySize, set to 0 to disable the
// in-hub limit (for example, when a reverse proxy already enforces one).
func WithMaxRequestBodySize(size int64) Option {
	return func(o *opt) error {
		o.maxRequestBodySize = size

		return nil
	}
}

// WithIssuers configures access-token verification, binding each trusted issuer
// (RFC 9068 §4) to its own verification material. It replaces the former
// per-role options: a token is verified only with the key(s) associated with
// its iss claim, so key material is never pooled across issuers.
//
// Each Issuer provides a Publisher and/or Subscriber Verifier (a nil Verifier
// means that role is not accepted for the issuer). Setting AuthorizationServer
// advertises the issuer in the hub's RFC 9728 protected resource metadata; a
// self-issued issuer (a key shared out of band) leaves it false.
func WithIssuers(issuers []Issuer) Option {
	return func(o *opt) error {
		if o.issuers == nil {
			o.issuers = make(map[string]issuerVerifier, len(issuers))
		}

		for _, iss := range issuers {
			if iss.Self {
				if iss.Identifier != "" || iss.AuthorizationServer {
					return ErrInvalidSelfIssuer
				}

				if o.selfIssuer != nil {
					return fmt.Errorf("%w: self issuer", ErrDuplicateIssuer)
				}
			} else if _, ok := o.issuers[iss.Identifier]; ok {
				return fmt.Errorf("%w: %q", ErrDuplicateIssuer, iss.Identifier)
			}

			iv, err := o.buildIssuerVerifier(iss)
			if err != nil {
				return err
			}

			if iss.Self {
				o.selfIssuer = &iv

				continue
			}

			o.issuers[iss.Identifier] = iv

			if iss.AuthorizationServer {
				o.authorizationServers = append(o.authorizationServers, iss.Identifier)
			}
		}

		return nil
	}
}

// WithPublicURLs restricts the hub to the given public URLs, pinning their
// scheme as well as their host. A request whose derived origin (scheme + host)
// is not one of them is rejected with 421 Misdirected Request, and the hub
// never derives an identity from an unlisted origin. This is the safety gate
// for a catch-all site block, where the fronting server does not already
// constrain the Host. Each value is an absolute URL; only its scheme and host
// (with optional port) are significant.
func WithPublicURLs(urls []string) Option {
	return func(o *opt) error {
		origins := make([]string, 0, len(urls))

		for _, raw := range urls {
			u, err := url.Parse(raw)
			if err != nil || !u.IsAbs() || u.Host == "" {
				return fmt.Errorf("%w: %q", ErrInvalidPublicURL, raw)
			}

			origins = append(origins, strings.ToLower(u.Scheme+"://"+u.Host))
		}

		o.allowedOrigins = origins

		return nil
	}
}

var errInvalidOrigin = errors.New(`invalid origin, must be a URL having only a scheme, a host and optionally a port, "*" or "null"`)

func validateOrigins(origins []string) error {
	for _, origin := range origins {
		switch origin {
		case "*", "null": //nolint:goconst
			continue
		}

		u, err := url.Parse(origin)
		if err != nil {
			return fmt.Errorf("%w: %w", errInvalidOrigin, err)
		}

		if !u.IsAbs() ||
			u.Opaque != "" ||
			u.User != nil ||
			u.Path != "" ||
			u.RawQuery != "" ||
			u.Fragment != "" {
			return fmt.Errorf("%q: %w", origin, errInvalidOrigin)
		}
	}

	return nil
}

// WithPublishOrigins sets the origins allowed to publish updates.
func WithPublishOrigins(origins []string) Option {
	return func(o *opt) error {
		if err := validateOrigins(origins); err != nil {
			return err
		}

		// wildcard support has been adapted from https://github.com/rs/cors/blob/1084d89a16921942356d1c831fbe523426cf836e/cors.go#L171
		// Copyright (c) 2014 Olivier Poitrey <rs@dailymotion.com>
		// MIT licensed, see NOTICE.
		for _, origin := range origins {
			// Note: for origins matching, the spec requires a case-sensitive matching.
			// As it may error-prone, we chose to ignore the spec here.
			origin = strings.ToLower(origin)
			if origin == "*" {
				// If "*" is present in the list, turn the whole list into a match all
				o.publishOriginsAll = true
				o.publishOrigins = nil
				o.publishWOrigins = nil

				break
			} else if prefix, suffix, found := strings.Cut(origin, "*"); found {
				if spansArbitraryOrigins(origin) {
					return fmt.Errorf("%q: %w", origin, ErrSpanningPublishOrigin)
				}

				// Split the origin in two: start and end string without the *
				w := wildcard{prefix, suffix}
				o.publishWOrigins = append(o.publishWOrigins, w)
			} else {
				o.publishOrigins = append(o.publishOrigins, origin)
			}
		}

		return nil
	}
}

// WithCORSOrigins sets the allowed CORS origins.
func WithCORSOrigins(origins []string) Option {
	return func(o *opt) error {
		if err := validateOrigins(origins); err != nil {
			return err
		}

		o.corsOrigins = origins

		return nil
	}
}

// WithTransport sets the transport to use.
func WithTransport(t Transport) Option {
	return func(o *opt) error {
		o.transport = t

		return nil
	}
}

// WithTopicMatcherStore sets the TopicMatcherStore instance to use.
func WithTopicMatcherStore(tms *TopicMatcherStore) Option {
	return func(o *opt) error {
		o.topicMatcherStore = tms

		return nil
	}
}

// WithCookieName sets the name of the authorization cookie (defaults to
// "__Secure-mercure_access_token"). The default "__Secure-" prefix makes user
// agents refuse the cookie over insecure transport; plain-HTTP deployments
// (local development) must configure a prefix-less name.
func WithCookieName(cookieName string) Option {
	return func(o *opt) error {
		o.cookieName = cookieName

		return nil
	}
}

// WithProtocolVersionCompatibility sets the version of the Mercure protocol
// to be backward compatible with (versions 7 and 8 are supported). The v8
// behaviors (URI Template selectors in the `topic` parameter, bare-string
// JWT claims, alternate topics, v8 subscription routes) additionally require
// a hub binary built with the deprecated_topic tag.
func WithProtocolVersionCompatibility(protocolVersionCompatibility int) Option {
	return func(o *opt) error {
		switch protocolVersionCompatibility {
		case 7, 8:
			o.protocolVersionCompatibility = protocolVersionCompatibility

			return nil
		default:
			return ErrUnsupportedProtocolVersion
		}
	}
}

// WithResourceIdentifier pins the hub's OAuth 2.0 resource identifier (RFC 9068
// `aud` value, advertised through RFC 9728 protected resource metadata) to a
// single static value. When unset, the hub derives the identifier from each
// request (the public URL the client contacted), so a hub reachable through
// several public URLs needs no configuration; set this only to force one
// canonical audience shared across every URL. A value ending in
// "/.well-known/mercure" also becomes the base URL for matching relative URL
// patterns and topics.
func WithResourceIdentifier(resourceIdentifier string) Option {
	return func(o *opt) error {
		o.resourceIdentifier = resourceIdentifier

		return nil
	}
}

// opt contains the available options.
//
// If you change this, also update the Caddy module and the documentation.
type opt struct {
	transport                    Transport
	topicMatcherStore            *TopicMatcherStore
	anonymous                    bool
	debug                        bool
	subscriptions                bool
	debugger                     bool
	playground                   bool
	playgroundTokenFunc          func(resourceIdentifier string) (string, error)
	logger                       *slog.Logger
	writeTimeout                 time.Duration
	drainTimeout                 time.Duration
	dispatchTimeout              time.Duration
	heartbeat                    time.Duration
	maxRequestBodySize           int64
	subscriptionLimits           SubscriptionLimits
	clientIPFunc                 func(*http.Request) string
	issuers                      map[string]issuerVerifier
	selfIssuer                   *issuerVerifier
	publisherConfigured          bool
	subscriberConfigured         bool
	metrics                      Metrics
	publishOriginsAll            bool
	publishOrigins               []string
	publishWOrigins              []wildcard
	corsOrigins                  []string
	allowedOrigins               []string
	cookieName                   string
	protocolVersionCompatibility int
	resourceIdentifier           string
	resourceMetadataURL          string
	authorizationServers         []string
	shortHMACKeys                []shortHMACKey
}

// shortHMACKey records a weak HMAC key until the logger is known.
type shortHMACKey struct {
	issuer string
	role   string
	minLen int
}

// noteShortHMACKey flags HMAC keys below the RFC 7518 §3.2 minimum; refusing them would break existing deployments.
func (o *opt) noteShortHMACKey(issuer, role string, v Verifier) {
	s, ok := v.(interface{ shortHMACKey() (int, bool) })
	if !ok {
		return
	}

	if minLen, short := s.shortHMACKey(); short {
		o.shortHMACKeys = append(o.shortHMACKeys, shortHMACKey{issuer: issuer, role: role, minLen: minLen})
	}
}

// buildIssuerVerifier builds the per-role verification material of iss.
func (o *opt) buildIssuerVerifier(iss Issuer) (issuerVerifier, error) {
	var iv issuerVerifier

	if iss.Publisher != nil {
		kf, algs, err := iss.Publisher.buildKeyfunc()
		if err != nil {
			return iv, fmt.Errorf("issuer %q: publisher: %w", iss.label(), err)
		}

		iv.publisher = roleVerifier{keyfunc: kf, algorithms: algs}
		o.publisherConfigured = true

		o.noteShortHMACKey(iss.label(), "publisher", iss.Publisher)
	}

	if iss.Subscriber != nil {
		kf, algs, err := iss.Subscriber.buildKeyfunc()
		if err != nil {
			return iv, fmt.Errorf("issuer %q: subscriber: %w", iss.label(), err)
		}

		iv.subscriber = roleVerifier{keyfunc: kf, algorithms: algs}
		o.subscriberConfigured = true

		o.noteShortHMACKey(iss.label(), "subscriber", iss.Subscriber)
	}

	if iv.publisher.keyfunc == nil && iv.subscriber.keyfunc == nil {
		return iv, fmt.Errorf("%w: %q", ErrIssuerMissingKey, iss.label())
	}

	return iv, nil
}

// roleVerifier holds the verification material for one role of one issuer.
type roleVerifier struct {
	keyfunc    jwt.Keyfunc
	algorithms []string
}

// issuerVerifier binds an issuer to its per-role verification material. A role
// with a nil keyfunc is not accepted for the issuer.
type issuerVerifier struct {
	publisher  roleVerifier
	subscriber roleVerifier
}

// configureIdentifiers wires the URL Pattern base and the statically
// configured resource identifier, then applies the modern-mode rules. When no
// resource identifier is configured the hub derives its identity from each
// request instead (see requestIdentity).
func (o *opt) configureIdentifiers() error {
	// A configured resource identifier that is a full hub URL doubles as the
	// URL Pattern base, so relative patterns and topics resolve per the
	// protocol without configuring the base twice. Without one, the base stays
	// the synthetic fallback (see urlPatternFallbackBase).
	if strings.HasSuffix(o.resourceIdentifier, defaultHubURL) {
		if err := o.topicMatcherStore.setBaseURL(o.resourceIdentifier); err != nil {
			return err
		}
	}

	// Build the RFC 9728 metadata URL once for the static override; when none
	// is configured the hub derives it per request.
	if o.resourceIdentifier != "" {
		o.resourceMetadataURL = buildResourceMetadataURL(o.resourceIdentifier)
	}

	// In modern mode the token iss claim must exactly match a trusted issuer,
	// so every configured issuer needs a non-empty identifier to match against.
	// (Configuring a verifier always creates an issuer, so no separate
	// "missing issuer" case exists.)
	if !o.compatClaimsEnabled() && (o.publisherConfigured || o.subscriberConfigured) {
		if _, ok := o.issuers[""]; ok {
			return ErrMissingIssuerIdentifier
		}
	}

	return o.applyModernDefaults()
}

// applyModernDefaults enforces the modern-mode invariant of an RFC 9728-shaped
// resource identifier. The JWS algorithm allowlist is pinned per issuer when
// the verifiers are built (see WithIssuers and buildKeyfunc).
func (o *opt) applyModernDefaults() error {
	if o.protocolVersionCompatibility != 0 {
		return nil
	}

	// The resource identifier is published as the RFC 9728 "resource" member
	// and checked against the token audience; strict clients ignore metadata
	// whose identifier is not a URL without a fragment.
	if o.resourceIdentifier != "" {
		u, err := url.Parse(o.resourceIdentifier)
		if err != nil || !u.IsAbs() || u.Host == "" || u.Fragment != "" {
			return ErrInvalidResourceIdentifier
		}

		if u.Scheme != schemeHTTPS {
			o.logger.Warn(`The resource identifier does not use the "https" scheme; strict RFC 9728 clients will ignore the hub's protected resource metadata.`)
		}
	}

	return nil
}

func (o *opt) isBackwardCompatiblyEnabledWith(version int) bool {
	return o.protocolVersionCompatibility != 0 && version >= o.protocolVersionCompatibility
}

// Hub stores channels with clients currently subscribed and allows to dispatch updates.
type Hub struct {
	*opt

	subscriptionLimiter *subscriptionLimiter
	handler             http.Handler
	ctx                 context.Context //nolint:containedctx

	// Separate from ctx, which config reloads cancel too.
	drainCh   chan struct{}
	drainOnce sync.Once
}

// NewHub creates a new Hub instance.
func NewHub(ctx context.Context, options ...Option) (*Hub, error) {
	opt := &opt{
		writeTimeout:       DefaultWriteTimeout,
		dispatchTimeout:    DefaultDispatchTimeout,
		heartbeat:          DefaultHeartbeat,
		maxRequestBodySize: DefaultMaxRequestBodySize,
	}

	for _, o := range options {
		if err := o(opt); err != nil {
			return nil, err
		}
	}

	if opt.logger == nil {
		opt.logger = slog.New(mercureHandler{slog.Default().Handler()})
	}

	for _, k := range opt.shortHMACKeys {
		opt.logger.LogAttrs(ctx, slog.LevelWarn, "The HMAC key is shorter than the hash output (RFC 7518 §3.2), which weakens token signatures: use a longer random secret.",
			slog.String("issuer", k.issuer), slog.String("role", k.role), slog.Int("min_length", k.minLen))
	}

	if slices.Contains(opt.publishOrigins, "null") {
		opt.logger.LogAttrs(ctx, slog.LevelWarn, `The "null" publish origin lets any site publish with a user's cookie: browsers send it for sandboxed iframes, data: URLs and local files.`)
	}

	if opt.topicMatcherStore == nil {
		tms, err := NewTopicMatcherStore(DefaultTopicMatcherStoreCacheSize)
		if err != nil {
			return nil, err
		}

		opt.topicMatcherStore = tms
	}

	if err := opt.configureIdentifiers(); err != nil {
		return nil, err
	}

	if opt.transport == nil {
		opt.transport = NewLocalTransport(NewSubscriberList(DefaultSubscriberListCacheSize))
	}

	if ttss, ok := opt.transport.(TransportTopicMatcherStore); ok {
		ttss.SetTopicMatcherStore(opt.topicMatcherStore)
	}

	if opt.metrics == nil {
		opt.metrics = NopMetrics{}
	}

	if opt.cookieName == "" {
		opt.cookieName = defaultCookieName
	}

	h := &Hub{opt: opt, ctx: ctx, drainCh: make(chan struct{}), subscriptionLimiter: &subscriptionLimiter{limits: opt.subscriptionLimits, tokens: make(map[[32]byte]int), clients: make(map[string]int)}}
	h.initHandler()

	return h, nil
}

// Stop stops the hub.
func (h *Hub) Stop(ctx context.Context) error {
	if err := h.transport.Close(ctx); err != nil {
		return fmt.Errorf("transport error: %w", err)
	}

	return nil
}

// Drain closes subscribers at random times within the drain timeout; call it on termination only, never on reload.
func (h *Hub) Drain() {
	h.drainOnce.Do(func() {
		close(h.drainCh)
	})
}

// limitRequestBody bounds the request body per WithMaxRequestBodySize; the
// protocol requires rejecting larger requests with a 413 status code, which
// handlers detect through the *http.MaxBytesError read failure.
func (h *Hub) limitRequestBody(w http.ResponseWriter, r *http.Request) {
	if h.maxRequestBodySize > 0 {
		r.Body = http.MaxBytesReader(w, r.Body, h.maxRequestBodySize)
	}
}
