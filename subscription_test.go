// Copyright (c) Kévin Dunglas <kevin@dunglas.dev>, https://mercure.rocks
// Licensed under AGPL-3.0-only with the Mercure Library Exception, see COPYRIGHT.

package mercure

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSubscriptionsHandlerAccessDenied(t *testing.T) {
	t.Parallel()

	hub := createDummy(t)

	req := httptest.NewRequest(http.MethodGet, subscriptionsURL, nil)
	w := httptest.NewRecorder()
	hub.SubscriptionsHandler(w, req)
	res := w.Result()
	assert.Equal(t, http.StatusUnauthorized, res.StatusCode)
	require.NoError(t, res.Body.Close())

	req = httptest.NewRequest(http.MethodGet, subscriptionsURL, nil)
	req.AddCookie(&http.Cookie{Name: defaultCookieName, Value: createDummyAuthorizedJWT(roleSubscriber, []string{"/.well-known/mercure/subscriptions/foo"})})

	w = httptest.NewRecorder()
	hub.SubscriptionsHandler(w, req)
	res = w.Result()
	assert.Equal(t, http.StatusForbidden, res.StatusCode)
	require.NoError(t, res.Body.Close())

	req = httptest.NewRequest(http.MethodGet, defaultHubURL+subscriptionsPath+"/bar", nil)
	req.AddCookie(&http.Cookie{Name: defaultCookieName, Value: createDummyAuthorizedJWT(roleSubscriber, []string{"/.well-known/mercure/subscriptions/foo"})})

	w = httptest.NewRecorder()
	hub.SubscriptionsHandler(w, req)
	res = w.Result()
	assert.Equal(t, http.StatusForbidden, res.StatusCode)
	require.NoError(t, res.Body.Close())
}

func TestSubscriptionHandlerAccessDenied(t *testing.T) {
	t.Parallel()

	hub := createDummy(t)

	req := httptest.NewRequest(http.MethodGet, defaultHubURL+subscriptionsPath+"/bar/baz", nil)
	w := httptest.NewRecorder()
	hub.SubscriptionHandler(w, req)
	res := w.Result()
	assert.Equal(t, http.StatusUnauthorized, res.StatusCode)
	require.NoError(t, res.Body.Close())

	req = httptest.NewRequest(http.MethodGet, defaultHubURL+subscriptionsPath+"/bar/baz", nil)
	req.AddCookie(&http.Cookie{Name: defaultCookieName, Value: createDummyAuthorizedJWT(roleSubscriber, []string{"/.well-known/mercure/subscriptions/foo"})})

	w = httptest.NewRecorder()
	hub.SubscriptionHandler(w, req)
	res = w.Result()
	assert.Equal(t, http.StatusForbidden, res.StatusCode)
	require.NoError(t, res.Body.Close())
}

// TestSubscriptionsHandlerAuthorizesAgainstPath verifies the subscription API
// authorizes against the request path only: a query string (here last_event_id)
// must not break an Exact subscribe grant that covers the path.
func TestSubscriptionsHandlerAuthorizesAgainstPath(t *testing.T) {
	t.Parallel()

	hub := createDummy(t)

	req := httptest.NewRequest(http.MethodGet, subscriptionsURL+"?last_event_id=foo", nil)
	req.AddCookie(&http.Cookie{Name: defaultCookieName, Value: createDummyAuthorizedJWT(roleSubscriber, []string{"/.well-known/mercure/subscriptions"})})

	w := httptest.NewRecorder()
	hub.SubscriptionsHandler(w, req)

	res := w.Result()
	defer res.Body.Close()

	assert.Equal(t, http.StatusOK, res.StatusCode)
}

func TestSubscriptionHandlersETag(t *testing.T) {
	t.Parallel()

	hub := createDummy(t)

	req := httptest.NewRequest(http.MethodGet, defaultHubURL+subscriptionsPath, nil)
	req.Header.Add("If-None-Match", `"`+EarliestLastEventID+`"`)
	req.AddCookie(&http.Cookie{Name: defaultCookieName, Value: createDummyAuthorizedJWT(roleSubscriber, []string{"/.well-known/mercure/subscriptions"})})

	w := httptest.NewRecorder()
	w.Header().Add("Vary", "Origin")
	hub.SubscriptionsHandler(w, req)
	res := w.Result()
	assert.Equal(t, http.StatusNotModified, res.StatusCode)
	assert.Equal(t, "private, must-revalidate", res.Header.Get("Cache-Control"))
	assert.ElementsMatch(t, []string{"Origin", "Authorization", "Cookie"}, res.Header.Values("Vary"))
	require.NoError(t, res.Body.Close())

	req = httptest.NewRequest(http.MethodGet, defaultHubURL+subscriptionsPath+"/foo/bar", nil)
	req.Header.Add("If-None-Match", `"`+EarliestLastEventID+`"`)
	req.AddCookie(&http.Cookie{Name: defaultCookieName, Value: createDummyAuthorizedJWT(roleSubscriber, []string{"/.well-known/mercure/subscriptions/foo/bar"})})

	w = httptest.NewRecorder()
	w.Header().Add("Vary", "Origin")
	hub.SubscriptionHandler(w, req)
	res = w.Result()
	assert.Equal(t, http.StatusNotModified, res.StatusCode)
	assert.Equal(t, "private, must-revalidate", res.Header.Get("Cache-Control"))
	assert.ElementsMatch(t, []string{"Origin", "Authorization", "Cookie"}, res.Header.Values("Vary"))
	require.NoError(t, res.Body.Close())
}

func TestETagValue(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct{ in, want string }{
		"plain":     {"urn:uuid:1", "urn:uuid:1"},
		"space":     {"a b", "a%20b"},
		"dquote":    {`a"b`, "a%22b"},
		"percent":   {"a%b", "a%25b"},
		"control":   {"a\nb", "a%0Ab"},
		"del":       {"a\x7fb", "a%7Fb"},
		"high byte": {"a\xc3\xa9", "a\xc3\xa9"}, // obs-text stays verbatim
		"empty":     {"", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tc.want, etagValue(tc.in))
		})
	}
}

func TestSubscriptionsHandler(t *testing.T) {
	t.Parallel()

	hub := createDummy(t)
	tms := &TopicMatcherStore{}
	logger := slog.Default()
	ctx := t.Context()

	s1 := NewLocalSubscriber("", logger, tms)
	s1.setMatchers(stringsToExactMatchers([]string{"https://example.com/foo"}), nil)
	require.NoError(t, hub.transport.AddSubscriber(ctx, s1))

	s2 := NewLocalSubscriber("", logger, tms)
	s2.setMatchers(stringsToExactMatchers([]string{"https://example.com/bar"}), nil)
	require.NoError(t, hub.transport.AddSubscriber(ctx, s2))

	req := httptest.NewRequest(http.MethodGet, defaultHubURL+subscriptionsPath, nil)
	req.AddCookie(&http.Cookie{Name: defaultCookieName, Value: createDummyAuthorizedJWT(roleSubscriber, []string{"/.well-known/mercure/subscriptions"})})

	w := httptest.NewRecorder()
	hub.SubscriptionsHandler(w, req)
	res := w.Result()
	assert.Equal(t, http.StatusOK, res.StatusCode)
	assert.Equal(t, "private, must-revalidate", res.Header.Get("Cache-Control"))
	assert.ElementsMatch(t, []string{"Authorization", "Cookie"}, res.Header.Values("Vary"))
	assert.Equal(t, "application/json", res.Header.Get("Content-Type"))
	require.NoError(t, res.Body.Close())

	// The document is plain JSON: no JSON-LD context must leak back in.
	assert.NotContains(t, w.Body.String(), "@context")

	var subscriptions subscriptionCollection
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &subscriptions))

	assert.Equal(t, subscriptionsURL, subscriptions.ID)
	assert.Equal(t, "subscriptions", subscriptions.Type)

	lastEventID, subscribers, _ := hub.transport.(TransportSubscribers).GetSubscribers(t.Context())

	// The reconciliation cursor is carried by the rel="mercure" Link header, not
	// a JSON body property.
	assert.Equal(t, hubLink+`; last-event-id="`+lastEventID+`"; type="mercure"; content-type="application/json"`, res.Header.Get("Link"))
	assert.NotContains(t, w.Body.String(), "last_event_id")
	require.NotEmpty(t, subscribers)

	for _, s := range subscribers {
		currentSubs := s.getSubscriptions(subscriptionFilter{}, true)
		require.NotEmpty(t, currentSubs)

		for _, sub := range currentSubs {
			assert.Contains(t, subscriptions.Subscriptions, sub)
		}
	}
}

// stalledWriter blocks on the first Write of a 200 response, like a client that never reads.
type stalledWriter struct {
	header  http.Header
	blocked chan struct{}
	release chan struct{}
	once    sync.Once
	status  int
}

func newStalledWriter() *stalledWriter {
	return &stalledWriter{header: http.Header{}, blocked: make(chan struct{}), release: make(chan struct{}), status: http.StatusOK}
}

func (w *stalledWriter) Header() http.Header { return w.header }

func (w *stalledWriter) WriteHeader(status int) { w.status = status }

func (w *stalledWriter) Write(b []byte) (int, error) {
	if w.status == http.StatusOK {
		w.once.Do(func() {
			close(w.blocked)
			<-w.release
		})
	}

	return len(b), nil
}

func liveHeap() uint64 {
	runtime.GC()

	var m runtime.MemStats
	runtime.ReadMemStats(&m)

	return m.HeapAlloc
}

// Subscribers choose the size of their entries: an unread collection must not
// hold a copy of it.
//
//nolint:paralleltest // Measures the live heap.
func TestSubscriptionsHandlerStalledReadersHoldNoDocument(t *testing.T) {
	hub := createDummy(t)

	// '"' costs 3 bytes in the entry's id and 2 in its match: about 2 MiB of document.
	patterns := make([]string, maxMatcherCount)
	for i := range patterns {
		patterns[i] = strconv.Itoa(i) + strings.Repeat(`"`, maxPatternLength-5)
	}

	s := NewLocalSubscriber("", slog.Default(), &TopicMatcherStore{})
	s.setMatchers(stringsToExactMatchers(patterns), nil)
	require.NoError(t, hub.transport.AddSubscriber(t.Context(), s))

	cookie := &http.Cookie{Name: defaultCookieName, Value: createDummyAuthorizedJWT(roleSubscriber, []string{"/.well-known/mercure/subscriptions"})}

	const requests = 40

	before := liveHeap()
	writers := make([]*stalledWriter, 0, requests)

	var wg sync.WaitGroup

	for range requests {
		req := httptest.NewRequest(http.MethodGet, defaultHubURL+subscriptionsPath, nil)
		req.AddCookie(cookie)

		w := newStalledWriter()
		writers = append(writers, w)

		wg.Go(func() { hub.SubscriptionsHandler(w, req) })
		<-w.blocked
	}

	held := int64(liveHeap()) - int64(before) //nolint:gosec

	for _, w := range writers {
		close(w.release)
	}

	wg.Wait()

	assert.Less(t, held, int64(8<<20), "stalled requests hold %d bytes", held)
}

// statusRecorder keeps the status of a response it passes through.
type statusRecorder struct {
	http.ResponseWriter

	status int
}

func (w *statusRecorder) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusRecorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// A client that stops reading releases its response, and with it the snapshot
// of subscribers, once the write deadline passes.
func TestSubscriptionAPIDropsStalledReaders(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		options []Option
		timeout time.Duration
		single  bool
	}{
		{"collection, dispatch timeout", []Option{WithDispatchTimeout(200 * time.Millisecond)}, 200 * time.Millisecond, false},
		{"subscription, dispatch timeout", []Option{WithDispatchTimeout(200 * time.Millisecond)}, 200 * time.Millisecond, true},
		{"collection, write timeout", []Option{WithDispatchTimeout(0), WithWriteTimeout(200 * time.Millisecond)}, 200 * time.Millisecond, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			hub := createDummy(t, tc.options...)

			// Larger than the socket buffers of both ends.
			s := NewLocalSubscriber("", slog.Default(), &TopicMatcherStore{})
			s.setMatchers(stringsToExactMatchers([]string{"https://example.com/foo"}), nil)
			s.SubscriptionPayloads = []any{strings.Repeat("a", 32<<20)}
			require.NoError(t, hub.transport.AddSubscriber(t.Context(), s))

			router := http.NewServeMux()
			router.HandleFunc("GET "+subscriptionMatchURL, hub.SubscriptionHandler)
			router.HandleFunc("GET "+subscriptionsURL, hub.SubscriptionsHandler)

			type result struct {
				status  int
				elapsed time.Duration
			}

			results := make(chan result, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				start := time.Now()
				rec := &statusRecorder{ResponseWriter: w}
				router.ServeHTTP(rec, r)

				results <- result{rec.status, time.Since(start)}
			}))
			t.Cleanup(server.Close)

			path := subscriptionsURL
			if tc.single {
				path += "/" + s.EscapedMatchers[0] + "/" + s.EscapedID
			}

			conn, err := net.Dial("tcp", server.Listener.Addr().String())
			require.NoError(t, err)
			t.Cleanup(func() { _ = conn.Close() })

			require.NoError(t, conn.(*net.TCPConn).SetReadBuffer(4096))

			_, err = conn.Write([]byte("GET " + path + " HTTP/1.1\r\nHost: example.com\r\nCookie: " +
				defaultCookieName + "=" + createDummyAuthorizedJWT(roleSubscriber, []string{"*"}) + "\r\n\r\n"))
			require.NoError(t, err)

			select {
			case res := <-results:
				assert.Equal(t, http.StatusOK, res.status)
				assert.GreaterOrEqual(t, res.elapsed, tc.timeout)
			case <-time.After(10 * time.Second):
				t.Fatal("the handler still writes to a client that stopped reading")
			}
		})
	}
}

// TestSubscriptionPayloadFromMatchingClaim verifies the spec rule: the payload
// attached to a subscription is the payload of the FIRST JWT subscribe-claim
// that matches the subscription's own matcher — not the claim at the same
// positional index.
// TestSubscriptionWireFormat pins the serialised form of a subscription
// document: compact, with <, > and & left unescaped, and map keys sorted. The
// escaping is deliberately absent (the hub never emits these documents into an
// HTML context); the sorting is deliberately present, so a payload carried by a
// token serialises identically on every dispatch.
func TestSubscriptionWireFormat(t *testing.T) {
	t.Parallel()

	sub := subscription{
		ID:         "/.well-known/mercure/subscriptions/exact/https%3A%2F%2Fexample.com/urn%3Auuid%3A1",
		Type:       "subscription",
		Subscriber: "urn:uuid:1",
		Match:      "https://example.com/books?a=1&b=<2>\u2028\u2029",
		MatchType:  "exact",
		Active:     true,
		Payload:    map[string]any{"z": 1, "a": "x", "m": true},
	}

	const want = `{"id":"/.well-known/mercure/subscriptions/exact/https%3A%2F%2Fexample.com/urn%3Auuid%3A1",` +
		`"type":"subscription","subscriber":"urn:uuid:1",` +
		"\"match\":\"https://example.com/books?a=1&b=<2>\u2028\u2029\"," +
		`"match_type":"exact","active":true,"payload":{"a":"x","m":true,"z":1}}`

	// Repeated: Go randomises map iteration, so an unsorted encoder would only
	// fail intermittently.
	for range 10 {
		j, err := jsonv2.Marshal(sub, subscriptionJSONOptions)
		require.NoError(t, err)
		// Byte-exact on purpose: JSONEq would compare semantically and ignore
		// the key order and escaping this test exists to pin.
		assert.Equal(t, want, string(j)) //nolint:testifylint
	}
}

// TestSubscriptionOmitsOnlyNilPayload guards the omitzero tag: a payload that
// encodes as an empty object is carried by the token and must survive, while an
// absent one stays absent.
func TestSubscriptionOmitsOnlyNilPayload(t *testing.T) {
	t.Parallel()

	withEmpty, err := jsonv2.Marshal(subscription{ID: "/x", Payload: map[string]any{}}, subscriptionJSONOptions)
	require.NoError(t, err)

	var withEmptyDecoded map[string]any
	require.NoError(t, json.Unmarshal(withEmpty, &withEmptyDecoded))
	assert.Contains(t, withEmptyDecoded, "payload", "an empty payload carried by the token must survive")
	assert.Empty(t, withEmptyDecoded["payload"])

	withNil, err := jsonv2.Marshal(subscription{ID: "/x"}, subscriptionJSONOptions)
	require.NoError(t, err)

	// A separate map: decoding into a populated one merges instead of replacing.
	var withNilDecoded map[string]any
	require.NoError(t, json.Unmarshal(withNil, &withNilDecoded))
	assert.NotContains(t, withNilDecoded, "payload")
}

func TestSubscriptionPayloadFromMatchingClaim(t *testing.T) {
	t.Parallel()

	hub := createDummy(t)
	logger := slog.Default()

	sub := NewLocalSubscriber("", logger, hub.topicMatcherStore)
	matchers, err := hub.parseMatchers(url.Values{
		"match": {"https://example.com/foo", "https://example.com/bar"},
	}, false)
	require.NoError(t, err)

	sub.Claims = detailClaims(t, hub.topicMatcherStore,
		// Non-matching detail first — must not be picked.
		subscribeDetail(map[string]any{"tag": "x"}, TopicMatcher{Type: MatcherTypeExact, Pattern: "https://other.example.com/x"}),
		// This URLPattern detail covers /foo AND /bar → gets picked as "first matching".
		subscribeDetail(map[string]any{"tag": "urlpattern"}, TopicMatcher{Type: MatcherTypeURLPattern, Pattern: "https://example.com/:id"}),
		// Exact detail for /bar — would only win if iteration reached it first.
		subscribeDetail(map[string]any{"tag": "exact-bar"}, TopicMatcher{Type: MatcherTypeExact, Pattern: "https://example.com/bar"}),
	)

	sub.setMatchers(matchers, nil)

	subs := sub.getSubscriptions(subscriptionFilter{}, true)
	require.Len(t, subs, 2)

	for _, s := range subs {
		p, ok := s.Payload.(map[string]any)
		require.True(t, ok, "payload must come from a matching detail")
		assert.Equal(t, "urlpattern", p["tag"], "first MATCHING detail wins, not the first detail by index")
	}
}

// TestSubscriptionHandlerMatchRoute exercises the
// /subscriptions/{match_type}/{match}/{subscriber} URL shape.
func TestSubscriptionHandlerMatchRoute(t *testing.T) {
	t.Parallel()

	hub := createDummy(t)
	ctx := t.Context()
	logger := slog.Default()

	sub := NewLocalSubscriber("", logger, hub.topicMatcherStore)
	matchers, err := hub.parseMatchers(url.Values{
		"match_urlpattern": {"https://example.com/:id"},
	}, false)
	require.NoError(t, err)
	sub.setMatchers(matchers, nil)
	require.NoError(t, hub.transport.AddSubscriber(ctx, sub))

	router := http.NewServeMux()
	router.HandleFunc("GET "+subscriptionMatchURL, hub.SubscriptionHandler)

	// Use the escaped matcher directly from the subscriber to avoid encoding drift.
	authURL := "/.well-known/mercure/subscriptions/" + sub.EscapedMatchers[0] + "/" + sub.EscapedID

	req := httptest.NewRequest(http.MethodGet, authURL, nil)
	req.AddCookie(&http.Cookie{Name: defaultCookieName, Value: createDummyAuthorizedJWT(roleSubscriber, []string{authURL})})

	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	res := w.Result()
	assert.Equal(t, http.StatusOK, res.StatusCode)
	assert.Equal(t, hubLink+`; last-event-id="`+EarliestLastEventID+`"; type="mercure"; content-type="application/json"`, res.Header.Get("Link"))
	require.NoError(t, res.Body.Close())

	var got subscription
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))

	assert.Equal(t, "https://example.com/:id", got.Match)
	assert.Equal(t, "urlpattern", got.MatchType)
	assert.Empty(t, got.Topic, "modern subscriptions must not emit the deprecated `topic` field")
	assert.NotContains(t, w.Body.String(), "last_event_id", "the cursor lives in the Link header, not the body")
}

// TestSubscriptionsHandlerDecodesPathOnce guards against unescaping path
// values a second time, which would turn "%25" into a different matcher.
func TestSubscriptionsHandlerDecodesPathOnce(t *testing.T) {
	t.Parallel()

	hub := createDummy(t)

	sub := NewLocalSubscriber("", slog.Default(), hub.topicMatcherStore)
	matchers, err := hub.parseMatchers(url.Values{paramMatch: {"https://example.com/100%25"}}, false)
	require.NoError(t, err)
	sub.setMatchers(matchers, nil)
	require.NoError(t, hub.transport.AddSubscriber(t.Context(), sub))

	router := http.NewServeMux()
	router.HandleFunc("GET "+subscriptionsForMatchURL, hub.SubscriptionsHandler)

	collURL := subscriptionsURL + "/" + sub.EscapedMatchers[0]

	req := httptest.NewRequest(http.MethodGet, collURL, nil)
	req.AddCookie(&http.Cookie{Name: defaultCookieName, Value: createDummyAuthorizedJWT(roleSubscriber, []string{collURL})})

	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var got subscriptionCollection
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
	require.Len(t, got.Subscriptions, 1)
	assert.Equal(t, "https://example.com/100%25", got.Subscriptions[0].Match)
}

// TestEscapeSubscriptionSegmentRoundTrip verifies the segment encoder
// produces only RFC 3986 unreserved characters and %XX sequences (a
// requirement for v8 URI-template subscription auth) AND that the
// resulting slug round-trips through url.PathUnescape — the decoder
// ServeMux applies to path values. Literal '+' from a hand-built
// client URL must also decode to literal '+'.
func TestEscapeSubscriptionSegmentRoundTrip(t *testing.T) {
	t.Parallel()

	cases := []struct {
		in       string
		wantBack string // what PathUnescape recovers
	}{
		{"https://example.com/foo", "https://example.com/foo"},
		{"foo+bar", "foo+bar"}, // server-encoded literal '+'
		{"foo bar", "foo bar"}, // space round-trips through %20
		{"a:b", "a:b"},         // ':' percent-encoded by encoder
		{"x?y&z=1", "x?y&z=1"}, // query-style chars
		{"https://example.com/{id}", "https://example.com/{id}"},
	}

	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			t.Parallel()

			escaped := escapeSubscriptionSegment(tc.in)
			// Output must contain only unreserved + %XX so URI Template
			// `{var}` matching keeps working.
			assert.NotContains(t, escaped, "+", "encoder must use %20, not '+', for spaces")

			got, err := url.PathUnescape(escaped)
			require.NoError(t, err)
			assert.Equal(t, tc.wantBack, got)
		})
	}

	// Literal '+' in a client-constructed URL decodes as literal '+',
	// not as a space.
	got, err := url.PathUnescape("foo+bar")
	require.NoError(t, err)
	assert.Equal(t, "foo+bar", got)
}

func TestSubscriptionAPIRequiresVerifierInEveryMode(t *testing.T) {
	t.Parallel()

	for _, mode := range []int{0, 7, 8} {
		t.Run(strconv.Itoa(mode), func(t *testing.T) {
			t.Parallel()

			opts := []Option{WithAnonymous(), WithSubscriptions()}
			if mode != 0 {
				opts = append(opts, WithProtocolVersionCompatibility(mode))
			}

			hub, err := NewHub(t.Context(), opts...)
			require.NoError(t, err)

			for _, path := range []string{subscriptionsURL, subscriptionsURL + "/exact/topic/subscriber"} {
				req := httptest.NewRequest(http.MethodGet, path, nil)
				w := httptest.NewRecorder()
				hub.ServeHTTP(w, req)
				assert.Equal(t, http.StatusNotFound, w.Code)
			}

			for _, handler := range []http.HandlerFunc{hub.SubscriptionsHandler, hub.SubscriptionHandler} {
				req := httptest.NewRequest(http.MethodGet, subscriptionsURL, nil)
				w := httptest.NewRecorder()
				handler(w, req)
				assert.Equal(t, http.StatusUnauthorized, w.Code)
			}
		})
	}
}
