// Copyright (c) Kévin Dunglas <kevin@dunglas.dev>, https://mercure.rocks
// Licensed under AGPL-3.0-only with the Mercure Library Exception, see COPYRIGHT.

package mercure

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) {
	flag.Parse()

	if !testing.Verbose() {
		slog.SetDefault(slog.New(slog.DiscardHandler))
	}

	os.Exit(m.Run())
}

func TestNewHub(t *testing.T) {
	t.Parallel()

	h := createDummy(t)

	assert.False(t, h.anonymous)
	assert.Equal(t, defaultCookieName, h.cookieName)
	assert.Equal(t, 40*time.Second, h.heartbeat)
	assert.Equal(t, 5*time.Second, h.dispatchTimeout)
	assert.Equal(t, 600*time.Second, h.writeTimeout)
}

func TestNewHubWithConfig(t *testing.T) {
	t.Parallel()

	h, err := NewHub(
		t.Context(),
		WithIssuers([]Issuer{{
			Identifier: testIssuer,
			Publisher:  Static{Key: []byte("foo"), Algorithm: jwt.SigningMethodHS256.Name},
			Subscriber: Static{Key: []byte("bar"), Algorithm: jwt.SigningMethodHS256.Name},
		}}),
		WithResourceIdentifier(testResourceIdentifier),
	)
	require.NotNil(t, h)
	require.NoError(t, err)
}

func TestStop(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		hub := createAnonymousDummy(t)
		ctx := t.Context()

		go func() {
			s := hub.transport.(*LocalTransport)

			var ready bool

			for !ready {
				s.RLock()
				ready = s.subscribers.Len() == 2
				s.RUnlock()
			}

			assert.NoError(t, hub.transport.Dispatch(ctx, &Update{
				Topics: []string{"https://example.com/foo"},
				Data:   "Hello World",
			}))

			assert.NoError(t, hub.Stop(ctx))
		}()

		for range 2 {
			go func() {
				req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match=https://example.com/foo", nil)

				w := newSubscribeRecorder()
				hub.SubscribeHandler(w, req)

				r := w.Result()
				assert.NoError(t, r.Body.Close())
				assert.Equal(t, 200, r.StatusCode)
			}()
		}

		synctest.Wait()
	})
}

func TestContextCancellation(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)

		hub, err := NewHub(ctx, WithAnonymous())
		require.NoError(t, err)

		t.Cleanup(func() {
			require.NoError(t, hub.Stop(ctx))
		})

		go func() {
			s := hub.transport.(*LocalTransport)

			var ready bool

			for !ready {
				s.RLock()
				ready = s.subscribers.Len() == 2
				s.RUnlock()
			}

			cancel()
		}()

		for range 2 {
			go func() {
				req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match=https://example.com/foo", nil)

				w := newSubscribeRecorder()
				hub.SubscribeHandler(w, req)

				r := w.Result()
				_ = r.Body.Close()
				assert.Equal(t, 200, r.StatusCode)
			}()
		}

		synctest.Wait()
	})
}

func TestWithProtocolVersionCompatibility(t *testing.T) {
	t.Parallel()

	op := &opt{}

	assert.False(t, op.isBackwardCompatiblyEnabledWith(7))

	o := WithProtocolVersionCompatibility(7)
	require.NoError(t, o(op))
	assert.Equal(t, 7, op.protocolVersionCompatibility)
	assert.True(t, op.isBackwardCompatiblyEnabledWith(7))
	assert.True(t, op.isBackwardCompatiblyEnabledWith(8))
	assert.False(t, op.isBackwardCompatiblyEnabledWith(6))
}

func TestWithProtocolVersionCompatibilityVersions(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		version int
		ok      bool
	}{
		{5, false},
		{6, false},
		{7, true},
		{8, true},
		{9, false},
	}

	for _, tc := range testCases {
		t.Run(fmt.Sprintf("version %d", tc.version), func(t *testing.T) {
			t.Parallel()

			o := WithProtocolVersionCompatibility(tc.version)

			if tc.ok {
				require.NoError(t, o(&opt{}))
			} else {
				require.Error(t, o(&opt{}))
			}
		})
	}
}

func TestWithIssuers(t *testing.T) {
	t.Parallel()

	op := &opt{}

	o := WithIssuers([]Issuer{{
		Identifier:          testIssuer,
		AuthorizationServer: true,
		Publisher:           KeyFunc{Keyfunc: func(_ *jwt.Token) (any, error) { return []byte{}, nil }},
		Subscriber:          Static{Key: []byte("subscriber"), Algorithm: "HS256"},
	}})
	require.NoError(t, o(op))

	iv, ok := op.issuers[testIssuer]
	require.True(t, ok)
	assert.NotNil(t, iv.publisher.keyfunc)
	assert.NotNil(t, iv.subscriber.keyfunc)
	assert.True(t, op.publisherConfigured)
	assert.True(t, op.subscriberConfigured)
	assert.Equal(t, []string{testIssuer}, op.authorizationServers)
	// A KeyFunc without an explicit allowlist gets the asymmetric default.
	assert.Equal(t, defaultJWTAlgorithms, iv.publisher.algorithms)
	assert.Equal(t, []string{"HS256"}, iv.subscriber.algorithms)
}

func TestWithIssuersRejectsDuplicate(t *testing.T) {
	t.Parallel()

	o := WithIssuers([]Issuer{
		{Identifier: testIssuer, Subscriber: Static{Key: []byte("s"), Algorithm: "HS256"}},
		{Identifier: testIssuer, Subscriber: Static{Key: []byte("s"), Algorithm: "HS256"}},
	})
	require.ErrorIs(t, o(&opt{}), ErrDuplicateIssuer)
}

func TestWithIssuersRejectsMissingKey(t *testing.T) {
	t.Parallel()

	o := WithIssuers([]Issuer{{Identifier: testIssuer}})
	require.ErrorIs(t, o(&opt{}), ErrIssuerMissingKey)
}

func TestWithIssuersRejectsMissingAlgorithm(t *testing.T) {
	t.Parallel()

	o := WithIssuers([]Issuer{{Identifier: testIssuer, Subscriber: Static{Key: []byte("s")}}})
	require.ErrorIs(t, o(&opt{}), ErrMissingAlgorithm)
}

func TestWithDebug(t *testing.T) {
	op := &opt{}

	o := WithDebug()
	require.NoError(t, o(op))
	require.True(t, op.debug)
}

func TestWithDebugger(t *testing.T) {
	t.Parallel()

	op := &opt{}

	o := WithDebugger()
	require.NoError(t, o(op))
	require.True(t, op.debugger)
}

func TestOriginsValidator(t *testing.T) {
	t.Parallel()

	op := &opt{}

	validOrigins := [][]string{
		{"*"},
		{"null"},
		{"https://example.com"},
		{"https://example.com:8000"},
		{"https://example.com", "https://example.org"},
		{"https://example.com", "*"},
		{"null", "https://example.com:3000"},
		{"capacitor://"},
		{"capacitor://www.example.com"},
		{"ionic://"},
		{"foobar://"},
		{"https://*.example.com"},
	}

	invalidOrigins := [][]string{
		{"f"},
		{"foo"},
		{"https://example.com", "bar"},
		{"https://example.com/"},
		{"https://user@example.com"},
		{"https://example.com:abc"},
		{"https://example.com", "https://example.org/hello"},
		{"https://example.com?query", "*"},
		{"null", "https://example.com:3000#fragment"},
	}

	for _, origins := range validOrigins {
		o := WithPublishOrigins(origins)
		require.NoError(t, o(op), "error while not expected for %#v", origins)

		o = WithCORSOrigins(origins)
		require.NoError(t, o(op), "error while not expected for %#v", origins)
	}

	for _, origins := range invalidOrigins {
		for _, o := range []Option{WithPublishOrigins(origins), WithCORSOrigins(origins)} {
			err := o(op)
			require.ErrorIs(t, err, errInvalidOrigin, "%#v", origins)
			assert.NotContains(t, err.Error(), "%!", "%#v", origins)
		}
	}
}

func TestPublishOriginsRejectSpanningWildcards(t *testing.T) {
	t.Parallel()

	for _, origin := range []string{"https://*example.com", "https://*.co.uk", "https://*"} {
		require.ErrorIs(t, WithPublishOrigins([]string{origin})(&opt{}), ErrSpanningPublishOrigin, origin)
	}

	require.NoError(t, WithPublishOrigins([]string{"https://*.example.co.uk"})(&opt{}))
}

func TestWithDrainTimeoutRejectsNegative(t *testing.T) {
	t.Parallel()

	require.ErrorIs(t, WithDrainTimeout(-time.Second)(&opt{}), ErrNegativeDrainTimeout)
	require.NoError(t, WithDrainTimeout(0)(&opt{}))
}

func TestSecurityHeaders(t *testing.T) {
	t.Parallel()

	hub := createAnonymousDummy(t, WithSubscriptions(), WithCORSOrigins([]string{"https://example.com"}), WithPlayground())

	form := url.Values{}
	form.Add("id", "id")
	form.Add("topic", "https://example.com/books/1")
	form.Add("data", "Hello!")
	form.Add("private", "on")

	req := httptest.NewRequest(http.MethodPost, defaultHubURL, strings.NewReader(form.Encode()))
	req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Add("Authorization", bearerPrefix+createDummyAuthorizedJWT(rolePublisher, []string{"*"}))

	w := httptest.NewRecorder()
	hub.ServeHTTP(w, req)

	resp := w.Result()

	t.Cleanup(func() {
		assert.NoError(t, resp.Body.Close())
	})

	assert.Equal(t, contentSecurityPolicy, resp.Header.Get("Content-Security-Policy"))
	assert.Equal(t, "nosniff", resp.Header.Get("X-Content-Type-Options"))
	assert.Equal(t, "DENY", resp.Header.Get("X-Frame-Options"))
	assert.Equal(t, "same-origin", resp.Header.Get("Cross-Origin-Opener-Policy"))
	require.NoError(t, resp.Body.Close())

	// Preflight request
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodOptions, defaultHubURL, nil)
	req.Header.Add("Origin", "https://example.com")
	req.Header.Add("Access-Control-Request-Headers", "authorization,cache-control,last-event-id")
	req.Header.Add("Access-Control-Request-Method", http.MethodGet)
	hub.ServeHTTP(w, req)

	resp2 := w.Result()
	require.NotNil(t, resp2)

	assert.Equal(t, "true", resp2.Header.Get("Access-Control-Allow-Credentials"))
	assert.Equal(t, "authorization,cache-control,last-event-id", resp2.Header.Get("Access-Control-Allow-Headers"))
	assert.Equal(t, "https://example.com", resp2.Header.Get("Access-Control-Allow-Origin"))
	require.NoError(t, resp2.Body.Close())

	// Subscriptions
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, defaultHubURL+subscriptionsPath, nil)
	hub.ServeHTTP(w, req)
	resp3 := w.Result()

	require.NotNil(t, resp3)
	assert.Equal(t, http.StatusUnauthorized, resp3.StatusCode)
	require.NoError(t, resp3.Body.Close())
}

func TestWithPublishDisabled(t *testing.T) {
	t.Parallel()

	h, err := NewHub(t.Context(), WithAnonymous())
	require.NoError(t, err)

	w := httptest.NewRecorder()

	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, defaultHubURL, nil))

	assert.Equal(t, http.StatusMethodNotAllowed, w.Code)
}

func TestWithSubscribeDisabled(t *testing.T) {
	t.Parallel()

	h, err := NewHub(t.Context(), WithIssuers([]Issuer{{Identifier: testIssuer, Publisher: Static{Key: []byte("!ChangeMe!"), Algorithm: "HS256"}}}), WithResourceIdentifier(testResourceIdentifier))
	require.NoError(t, err)

	w := httptest.NewRecorder()

	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, defaultHubURL, nil))

	assert.Equal(t, http.StatusMethodNotAllowed, w.Code)
}

// waitSubscribers waits until the LocalTransport reports exactly n live
// subscribers. Used to synchronize tests that need subscribers registered
// before a Dispatch or context cancel runs. Sleeps between checks to avoid
// busy-spinning, and fails the test via tb.Fatalf after 5s so a genuinely
// stuck expectation surfaces as a clear error instead of a hung suite.
func waitSubscribers(tb testing.TB, transport *LocalTransport, n int) {
	tb.Helper()

	const timeout = 5 * time.Second

	deadline := time.Now().Add(timeout)

	for {
		transport.RLock()
		got := transport.subscribers.Len()
		transport.RUnlock()

		if got == n {
			return
		}

		if !time.Now().Before(deadline) {
			tb.Fatalf("waited %s for %d subscribers, have %d", timeout, n, got)
		}

		time.Sleep(time.Millisecond)
	}
}

func createDummy(tb testing.TB, options ...Option) *Hub {
	tb.Helper()

	tms, err := NewTopicMatcherStore(0)
	require.NoError(tb, err)

	options = append(
		[]Option{
			testIssuerOption(),
			WithResourceIdentifier(testResourceIdentifier),
			WithTopicMatcherStore(tms),
		},
		options...,
	)

	h, err := NewHub(tb.Context(), options...)
	require.NoError(tb, err)

	return h
}

func createAnonymousDummy(tb testing.TB, options ...Option) *Hub {
	tb.Helper()

	options = append(
		[]Option{WithAnonymous()},
		options...,
	)

	return createDummy(tb, options...)
}

// testResourceIdentifier is the audience minted access tokens carry and that
// createDummy configures the hub with.
func TestNewHubInvalidResourceIdentifier(t *testing.T) {
	t.Parallel()

	for _, ri := range []string{"foo", "/relative", "https://example.com/x#frag"} {
		_, err := NewHub(t.Context(), WithResourceIdentifier(ri))
		require.ErrorIs(t, err, ErrInvalidResourceIdentifier, ri)
	}
}

// Short HMAC keys are accepted for backward compatibility but reported once per issuer role.
func TestNewHubWarnsShortHMACKey(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer

	_, err := NewHub(t.Context(),
		WithResourceIdentifier(testResourceIdentifier),
		WithIssuers([]Issuer{{
			Identifier: testIssuer,
			Publisher:  Static{Key: []byte("short"), Algorithm: "HS256"},
			Subscriber: Static{Key: []byte(strings.Repeat("k", 32)), Algorithm: "HS256"},
		}, {
			Identifier: "https://auth.example.com",
			Subscriber: KeyFunc{Keyfunc: func(*jwt.Token) (any, error) { return nil, ErrInvalidJWT }},
		}}),
		WithLogger(slog.New(slog.NewJSONHandler(&buf, nil))),
	)
	require.NoError(t, err)

	logs := buf.String()
	assert.Equal(t, 1, strings.Count(logs, "RFC 7518"))
	assert.Contains(t, logs, `"issuer":"`+testIssuer+`","role":"publisher","min_length":32`)
	assert.NotContains(t, logs, "short\"")
}

// Listing "null" stays allowed for file:// apps, but the operator is told what it opens.
func TestNewHubWarnsNullPublishOrigin(t *testing.T) {
	t.Parallel()

	for origins, warned := range map[string]bool{
		"https://app.example.com null": true,
		"https://app.example.com":      false,
	} {
		var buf bytes.Buffer

		_, err := NewHub(t.Context(), WithPublishOrigins(strings.Fields(origins)), WithLogger(slog.New(slog.NewJSONHandler(&buf, nil))))
		require.NoError(t, err)
		assert.Equal(t, warned, strings.Contains(buf.String(), `The \"null\" publish origin`), origins)
	}
}

// A token-validating hub in modern mode now accepts several issuers, each with
// its own key material.
func TestNewHubAcceptsMultipleIssuers(t *testing.T) {
	t.Parallel()

	_, err := NewHub(t.Context(),
		WithResourceIdentifier(testResourceIdentifier),
		WithIssuers([]Issuer{
			{Identifier: "https://a.example.com", Publisher: Static{Key: []byte("a"), Algorithm: "HS256"}},
			{Identifier: "https://b.example.com", Publisher: Static{Key: []byte("b"), Algorithm: "HS256"}},
		}),
	)
	require.NoError(t, err)
}

// A modern-mode issuer must have a non-empty identifier to match the iss claim.
func TestNewHubRejectsEmptyIssuerIdentifier(t *testing.T) {
	t.Parallel()

	_, err := NewHub(t.Context(),
		WithResourceIdentifier(testResourceIdentifier),
		WithIssuers([]Issuer{{Subscriber: Static{Key: []byte("s"), Algorithm: "HS256"}}}),
	)
	require.ErrorIs(t, err, ErrMissingIssuerIdentifier)
}

// A resource identifier that is the full hub URL doubles as the URL Pattern
// base.
func TestNewHubDerivesPatternBaseFromResourceIdentifier(t *testing.T) {
	t.Parallel()

	h, err := NewHub(t.Context(), WithResourceIdentifier(testResourceIdentifier))
	require.NoError(t, err)
	assert.Equal(t, testResourceIdentifier, h.topicMatcherStore.baseURL)
}

// A key function configured without an explicit algorithm allowlist gets the
// default asymmetric list in modern mode, so an HMAC token cannot abuse a
// public key set (algorithm confusion).
func TestNewHubDefaultJWTAlgorithms(t *testing.T) {
	t.Parallel()

	called := false

	h, err := NewHub(t.Context(),
		WithResourceIdentifier(testResourceIdentifier),
		WithIssuers([]Issuer{{
			Identifier: testIssuer,
			Subscriber: KeyFunc{Keyfunc: func(*jwt.Token) (any, error) {
				called = true

				return []byte("subscriber"), nil
			}},
		}}),
	)
	require.NoError(t, err)
	assert.Equal(t, defaultJWTAlgorithms, h.issuers[testIssuer].subscriber.algorithms)
	assert.Empty(t, h.issuers[testIssuer].publisher.algorithms)

	// An HS256 token is rejected before the key function runs, though it
	// would return the right secret: the algorithm is not in the default allowlist.
	r, _ := http.NewRequest(http.MethodGet, defaultHubURL, nil)
	r.Header.Add("Authorization", bearerPrefix+createDummyAuthorizedJWT(roleSubscriber, []string{"foo"}))

	_, err = h.authorize(r, false)
	require.ErrorIs(t, err, ErrInvalidJWT)
	require.ErrorIs(t, err, jwt.ErrTokenSignatureInvalid)
	assert.False(t, called)
}

// A verifier without an algorithm allowlist accepts no token, never the header's algorithm.
func TestEmptyJWTAlgorithmsRejectsToken(t *testing.T) {
	t.Parallel()

	h := createDummy(t)
	iv := h.issuers[testIssuer]
	iv.publisher.algorithms = nil
	h.issuers[testIssuer] = iv

	_, err := h.validateJWT(createDummyAuthorizedJWT(rolePublisher, []string{"foo"}), true, testResourceIdentifier)
	require.ErrorIs(t, err, ErrInvalidJWT)
	require.ErrorIs(t, err, jwt.ErrTokenSignatureInvalid)
}

// TestCompatModeDefaultJWTAlgorithms ensures the asymmetric-only default
// allowlist is applied to a bare key function in compatibility mode too: a
// relaxed protocol version must not reopen the algorithm-confusion hole.
func TestCompatModeDefaultJWTAlgorithms(t *testing.T) {
	t.Parallel()

	h, err := NewHub(t.Context(),
		WithProtocolVersionCompatibility(7),
		WithIssuers([]Issuer{{
			Identifier: testIssuer,
			Subscriber: KeyFunc{Keyfunc: func(*jwt.Token) (any, error) { return []byte("subscriber"), nil }},
		}}),
	)
	require.NoError(t, err)
	assert.Equal(t, defaultJWTAlgorithms, h.issuers[testIssuer].subscriber.algorithms)

	// An HS256 token is rejected at parse time even though the key function
	// would return the matching secret: the algorithm is not in the allowlist.
	r, _ := http.NewRequest(http.MethodGet, defaultHubURL, nil)
	r.Header.Add("Authorization", bearerPrefix+createDummyAuthorizedJWT(roleSubscriber, []string{"foo"}))

	_, err = h.authorize(r, false)
	require.ErrorIs(t, err, ErrInvalidJWT)
}

const testResourceIdentifier = "https://example.com/.well-known/mercure"

// testIssuer is the trusted issuer identifier minted access tokens carry and
// that createDummy configures the hub with.
const testIssuer = "https://example.com"

// testIssuerOption returns the default single-issuer test configuration: the
// trusted issuer testIssuer with static HMAC keys for both roles ("publisher"
// and "subscriber").
func testIssuerOption() Option {
	return WithIssuers([]Issuer{{
		Identifier: testIssuer,
		Publisher:  Static{Key: []byte("publisher"), Algorithm: "HS256"},
		Subscriber: Static{Key: []byte("subscriber"), Algorithm: "HS256"},
	}})
}

func createDummyAuthorizedJWT(r role, topics []string) string {
	return createDummyAuthorizedJWTWithPayload(r, topics, struct {
		Foo string `json:"foo"`
	}{Foo: "bar"})
}

// stringsToDetailTopics wraps topic strings into Exact detailTopics.
func stringsToDetailTopics(patterns []string) []detailTopic {
	topics := make([]detailTopic, len(patterns))
	for i, p := range patterns {
		topics[i] = detailTopic{TopicMatcher{Type: MatcherTypeExact, Pattern: p}}
	}

	return topics
}

func createDummyAuthorizedJWTWithPayload(r role, topics []string, payload any) string {
	var (
		action mercureAction
		key    []byte
	)

	switch r {
	case rolePublisher:
		action, key = actionPublish, []byte("publisher")
	case roleSubscriber:
		action, key = actionSubscribe, []byte("subscriber")
	}

	// An empty topic list means "grant nothing": a mercure detail must carry
	// at least one topic, so emit no authorization details at all.
	var details []authorizationDetail

	if len(topics) > 0 {
		detail := authorizationDetail{
			Type:    authorizationDetailTypeMercure,
			Actions: []mercureAction{action},
			Topics:  stringsToDetailTopics(topics),
		}
		if r == roleSubscriber {
			detail.Payload = payload
		}

		details = []authorizationDetail{detail}
	}

	return mintAccessToken(key, testResourceIdentifier, details)
}

// mintAccessToken signs an RFC 9068 access token (typ at+jwt, trusted issuer,
// audience set, exp in one hour) carrying the given authorization details.
func mintAccessToken(key []byte, audience string, details []authorizationDetail) string {
	token := jwt.New(jwt.SigningMethodHS256)
	token.Header["typ"] = atJWTType
	token.Claims = &claims{
		Issuer:               testIssuer,
		Audience:             jwt.ClaimStrings{audience},
		IssuedAt:             jwt.NewNumericDate(time.Now()),
		ExpiresAt:            jwt.NewNumericDate(time.Now().Add(time.Hour)),
		AuthorizationDetails: details,
	}

	tokenString, _ := token.SignedString(key)

	return tokenString
}

func createDummyUnauthorizedJWT() string {
	token := jwt.New(jwt.SigningMethodHS256)
	tokenString, _ := token.SignedString([]byte("unauthorized"))

	return tokenString
}

func createDummyNoneSignedJWT() string {
	token := jwt.New(jwt.SigningMethodNone)
	// The generated token must have more than 41 chars
	token.Claims = jwt.RegisteredClaims{Subject: "me"}
	tokenString, _ := token.SignedString(jwt.UnsafeAllowNoneSignatureType)

	return tokenString
}

// A subscription answers with Mercure-Last-Event-Id, the cursor to resume
// from. A fetch-based cross-origin subscriber cannot read it unless CORS
// exposes it.
func TestCORSExposesTheLastEventIDCursor(t *testing.T) {
	t.Parallel()

	hub := createAnonymousDummy(t, WithCORSOrigins([]string{"https://example.com"}))

	req := httptest.NewRequest(http.MethodGet, defaultHubURL, nil)
	req.Header.Set("Origin", "https://example.com")

	w := httptest.NewRecorder()
	hub.ServeHTTP(w, req)

	resp := w.Result()

	t.Cleanup(func() {
		assert.NoError(t, resp.Body.Close())
	})

	assert.Contains(t, resp.Header.Get("Access-Control-Expose-Headers"), "Mercure-Last-Event-Id")
}
