// Copyright (c) Kévin Dunglas <kevin@dunglas.dev>, https://mercure.rocks
// Licensed under AGPL-3.0-only with the Mercure Library Exception, see COPYRIGHT.

package mercure

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type responseWriterMock struct{}

func (m *responseWriterMock) Header() http.Header {
	return http.Header{}
}

func (m *responseWriterMock) Write([]byte) (int, error) {
	return 0, nil
}

func (m *responseWriterMock) WriteHeader(_ int) {
}

type responseTester struct {
	header             http.Header
	body               string
	expectedStatusCode int
	expectedBody       string
	cancel             context.CancelFunc
	tb                 testing.TB
}

func (rt *responseTester) Header() http.Header {
	if rt.header == nil {
		return http.Header{}
	}

	return rt.header
}

func (rt *responseTester) Write(buf []byte) (int, error) {
	rt.body += string(buf)

	if rt.body == rt.expectedBody {
		rt.cancel()
	} else if !strings.HasPrefix(rt.expectedBody, rt.body) {
		defer rt.cancel()

		mess := fmt.Sprintf(`Received body "%s" doesn't match expected body "%s"`, rt.body, rt.expectedBody)
		if rt.tb == nil {
			panic(mess)
		}

		rt.tb.Error(mess)
	}

	return len(buf), nil
}

func (rt *responseTester) WriteHeader(statusCode int) {
	if rt.tb != nil {
		assert.Equal(rt.tb, rt.expectedStatusCode, statusCode)
	}
}

func (rt *responseTester) Flush() {
}

func (rt *responseTester) SetWriteDeadline(_ time.Time) error {
	return nil
}

type subscribeRecorder struct {
	*httptest.ResponseRecorder

	writeDeadline time.Time
}

func newSubscribeRecorder() *subscribeRecorder {
	return &subscribeRecorder{ResponseRecorder: httptest.NewRecorder()}
}

// sseSubscriptions decodes every subscription document carried by an SSE
// stream. Assertions then run against the document rather than against its
// serialised form, so they survive a change of JSON formatting.
func sseSubscriptions(tb testing.TB, stream string) []subscription {
	tb.Helper()

	var subs []subscription

	for frame := range strings.SplitSeq(stream, "\n\n") {
		var data []string

		for line := range strings.SplitSeq(frame, "\n") {
			if after, ok := strings.CutPrefix(line, "data:"); ok {
				data = append(data, strings.TrimPrefix(after, " "))
			}
		}

		if len(data) == 0 {
			continue
		}

		// Per the SSE grammar the data lines of a frame are joined with LF.
		var sub subscription
		require.NoError(tb, json.Unmarshal([]byte(strings.Join(data, "\n")), &sub))

		subs = append(subs, sub)
	}

	return subs
}

func (r *subscribeRecorder) SetWriteDeadline(deadline time.Time) error {
	if deadline.After(r.writeDeadline) {
		r.writeDeadline = deadline
	}

	return nil
}

func (r *subscribeRecorder) Write(buf []byte) (int, error) {
	if r.expired() {
		return 0, os.ErrDeadlineExceeded
	}

	return r.ResponseRecorder.Write(buf)
}

func (r *subscribeRecorder) WriteString(str string) (int, error) {
	if r.expired() {
		return 0, os.ErrDeadlineExceeded
	}

	return r.WriteString(str)
}

func (r *subscribeRecorder) FlushError() error {
	if r.expired() {
		return os.ErrDeadlineExceeded
	}

	r.Flush()

	return nil
}

// expired reports whether the write deadline has passed; a zero deadline means none.
func (r *subscribeRecorder) expired() bool {
	return !r.writeDeadline.IsZero() && time.Now().After(r.writeDeadline)
}

func TestSubscribeNotAFlusher(t *testing.T) {
	t.Parallel()

	hub := createAnonymousDummy(t)

	go func() {
		s := hub.transport.(*LocalTransport)

		var ready bool

		for !ready {
			s.RLock()
			ready = s.subscribers.Len() != 0
			s.RUnlock()
		}

		_ = hub.transport.Dispatch(t.Context(), &Update{
			Topics: []string{"https://example.com/foo"},
			Data:   "Hello World",
		})
	}()

	assert.Panics(t, func() {
		hub.SubscribeHandler(
			&responseWriterMock{},
			httptest.NewRequest(http.MethodGet, defaultHubURL+"?match=https://example.com/foo", nil),
		)
	})
}

func TestSubscribeNoCookie(t *testing.T) {
	t.Parallel()

	hub := createDummy(t)

	req := httptest.NewRequest(http.MethodGet, defaultHubURL, nil)
	w := httptest.NewRecorder()

	hub.SubscribeHandler(w, req)

	resp := w.Result()

	t.Cleanup(func() {
		require.NoError(t, resp.Body.Close())
	})

	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	assert.Equal(t, http.StatusText(http.StatusUnauthorized)+"\n", w.Body.String())
}

func TestSubscribeInvalidJWT(t *testing.T) {
	t.Parallel()

	hub := createDummy(t)

	req := httptest.NewRequest(http.MethodGet, defaultHubURL, nil)
	w := httptest.NewRecorder()

	req.AddCookie(&http.Cookie{Name: defaultCookieName, Value: "invalid"})

	hub.SubscribeHandler(w, req)

	resp := w.Result()

	t.Cleanup(func() {
		require.NoError(t, resp.Body.Close())
	})

	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	assert.Equal(t, http.StatusText(http.StatusUnauthorized)+"\n", w.Body.String())
}

func TestSubscribeUnauthorizedJWT(t *testing.T) {
	t.Parallel()

	hub := createDummy(t)

	req := httptest.NewRequest(http.MethodGet, defaultHubURL, nil)
	w := httptest.NewRecorder()

	req.AddCookie(&http.Cookie{Name: defaultCookieName, Value: createDummyUnauthorizedJWT()})
	req.Header = http.Header{"Cookie": []string{w.Header().Get("Set-Cookie")}}

	hub.SubscribeHandler(w, req)

	resp := w.Result()

	t.Cleanup(func() {
		require.NoError(t, resp.Body.Close())
	})

	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	assert.Equal(t, http.StatusText(http.StatusUnauthorized)+"\n", w.Body.String())
}

func TestSubscribeInvalidAlgJWT(t *testing.T) {
	t.Parallel()

	hub := createDummy(t)

	req := httptest.NewRequest(http.MethodGet, defaultHubURL, nil)
	w := httptest.NewRecorder()

	req.AddCookie(&http.Cookie{Name: defaultCookieName, Value: createDummyNoneSignedJWT()})

	hub.SubscribeHandler(w, req)

	resp := w.Result()

	t.Cleanup(func() {
		require.NoError(t, resp.Body.Close())
	})

	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	assert.Equal(t, http.StatusText(http.StatusUnauthorized)+"\n", w.Body.String())
}

// TestSubscribeJWTAlgorithmsPinned verifies the algorithm allowlist is enforced
// on the keyfunc (JWKS-style) path: a token whose alg is outside the allowlist
// is rejected at parse time, regardless of its signature.
func TestSubscribeJWTAlgorithmsPinned(t *testing.T) {
	t.Parallel()

	// A keyfunc returning the HMAC secret for any token, like a JWKS-backed
	// keyfunc that does not by itself pin the algorithm.
	kf := func(*jwt.Token) (any, error) { return []byte("subscriber"), nil }

	tms, err := NewTopicMatcherStore(0)
	require.NoError(t, err)

	hub, err := NewHub(t.Context(),
		WithAnonymous(),
		WithResourceIdentifier(testResourceIdentifier),
		WithIssuers([]Issuer{{
			Identifier: testIssuer,
			Subscriber: KeyFunc{Keyfunc: kf, Algorithms: []string{jwt.SigningMethodRS256.Name}},
		}}),
		WithTopicMatcherStore(tms),
	)
	require.NoError(t, err)

	// HS256 token: outside the RS256 allowlist.
	token := mintAccessToken([]byte("subscriber"), testResourceIdentifier, []authorizationDetail{{
		Type: authorizationDetailTypeMercure, Actions: []mercureAction{actionSubscribe},
		Topics: []detailTopic{{TopicMatcher{MatcherTypeExact, "https://example.com/foo"}}},
	}})

	req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match=https://example.com/foo", nil)
	req.Header.Add("Authorization", bearerPrefix+token)

	w := httptest.NewRecorder()
	hub.SubscribeHandler(w, req)

	resp := w.Result()

	t.Cleanup(func() {
		require.NoError(t, resp.Body.Close())
	})

	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
}

func TestSubscribeNoTopic(t *testing.T) {
	t.Parallel()

	hub := createAnonymousDummy(t)

	req := httptest.NewRequest(http.MethodGet, defaultHubURL, nil)
	w := httptest.NewRecorder()
	hub.SubscribeHandler(w, req)

	resp := w.Result()

	t.Cleanup(func() {
		require.NoError(t, resp.Body.Close())
	})

	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	assert.Equal(t, "missing \"match\" subscription parameter\n", w.Body.String())
}

func TestSubscribeTooManyTopics(t *testing.T) {
	t.Parallel()

	hub := createAnonymousDummy(t)

	q := url.Values{}
	for i := 0; i <= maxMatcherCount; i++ {
		q.Add("match", "https://example.com/foo")
	}

	req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?"+q.Encode(), nil)
	w := httptest.NewRecorder()
	hub.SubscribeHandler(w, req)

	resp := w.Result()

	t.Cleanup(func() {
		require.NoError(t, resp.Body.Close())
	})

	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
}

func TestSubscribeTooManyClaimMatchers(t *testing.T) {
	t.Parallel()

	hub := createDummy(t)

	scope := make([]string, maxClaimMatchers+1)
	for i := range scope {
		scope[i] = "https://example.com/foo"
	}

	req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match=https://example.com/foo", nil)
	req.Header.Add("Authorization", bearerPrefix+createDummyAuthorizedJWT(roleSubscriber, scope))

	w := httptest.NewRecorder()
	hub.SubscribeHandler(w, req)

	resp := w.Result()

	t.Cleanup(func() {
		require.NoError(t, resp.Body.Close())
	})

	// Too many topics in a single authorization detail → invalid_token.
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
}

var errFailedToAddSubscriber = errors.New("failed to add a subscriber")

type addSubscriberErrorTransport struct{}

func (*addSubscriberErrorTransport) Dispatch(_ context.Context, _ *Update) error {
	return nil
}

func (*addSubscriberErrorTransport) AddSubscriber(_ context.Context, _ *LocalSubscriber) error {
	return errFailedToAddSubscriber
}

func (*addSubscriberErrorTransport) RemoveSubscriber(_ context.Context, _ *LocalSubscriber) error {
	return nil
}

func (*addSubscriberErrorTransport) GetSubscribers(_ context.Context) (string, []*LocalSubscriber, error) {
	return "", []*LocalSubscriber{}, nil
}

func (*addSubscriberErrorTransport) Close(_ context.Context) error {
	return nil
}

func TestSubscribeAddSubscriberError(t *testing.T) {
	t.Parallel()

	hub := createAnonymousDummy(t, WithTransport(&addSubscriberErrorTransport{}))

	req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match=foo", nil)
	w := httptest.NewRecorder()

	hub.SubscribeHandler(w, req)

	resp := w.Result()

	t.Cleanup(func() {
		require.NoError(t, resp.Body.Close())
	})

	assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
	assert.Equal(t, http.StatusText(http.StatusServiceUnavailable)+"\n", w.Body.String())
}

func TestSubscribeQueryMethod(t *testing.T) {
	t.Parallel()

	hub := createAnonymousDummy(t)
	ctx := t.Context()

	go func() {
		s := hub.transport.(*LocalTransport)

		var ready bool

		for !ready {
			s.RLock()
			ready = s.subscribers.Len() == 1
			s.RUnlock()
		}

		_ = hub.transport.Dispatch(ctx, &Update{
			Topics: []string{"https://example.com/books/1"},
			Data:   "Hello World", ID: "b",
		})
	}()

	reqCtx, cancel := context.WithCancel(t.Context())
	// Topics travel in the QUERY request body instead of the URL.
	body := url.Values{"match": {"https://example.com/books/1"}}.Encode()
	req := httptest.NewRequest(methodQuery, defaultHubURL, strings.NewReader(body)).WithContext(reqCtx)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	w := &responseTester{
		expectedStatusCode: http.StatusOK,
		expectedBody:       ":\nid: b\ndata: Hello World\n\n",
		tb:                 t,
		cancel:             cancel,
	}
	hub.SubscribeHandler(w, req)
}

func subscribe(tb testing.TB, numberOfSubscribers int) {
	tb.Helper()

	hub := createAnonymousDummy(tb)
	ctx := tb.Context()

	go func() {
		s := hub.transport.(*LocalTransport)

		var ready bool

		for !ready {
			s.RLock()
			ready = s.subscribers.Len() == numberOfSubscribers
			s.RUnlock()
		}

		_ = hub.transport.Dispatch(ctx, &Update{
			Topics: []string{"https://example.com/not-subscribed"},
			Data:   "Hello World", ID: "a",
		})
		_ = hub.transport.Dispatch(ctx, &Update{
			Topics: []string{"https://example.com/books/1"},
			Data:   "Hello World", ID: "b",
		})
		_ = hub.transport.Dispatch(ctx, &Update{
			Topics: []string{"https://example.com/reviews/22"},
			Data:   "Great", ID: "c",
		})
		_ = hub.transport.Dispatch(ctx, &Update{
			Topics: []string{"https://example.com/hub?topic=faulty{iri"},
			Data:   "Faulty IRI", ID: "d",
		})
		_ = hub.transport.Dispatch(ctx, &Update{
			Topics: []string{"string"},
			Data:   "string", ID: "e",
		})
	}()

	var wg sync.WaitGroup

	for range numberOfSubscribers {
		wg.Go(func() {
			ctx, cancel := context.WithCancel(tb.Context())
			req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match=https://example.com/books/1&match=string&match_urlpattern=https://example.com/reviews/:id&match=https://example.com/hub?topic=faulty{iri", nil).WithContext(ctx)

			w := &responseTester{
				expectedStatusCode: http.StatusOK,
				expectedBody:       ":\nid: b\ndata: Hello World\n\nid: c\ndata: Great\n\nid: d\ndata: Faulty IRI\n\nid: e\ndata: string\n\n",
				tb:                 tb,
				cancel:             cancel,
			}
			hub.SubscribeHandler(w, req)
		})
	}

	wg.Wait()
}

func TestSubscribe(t *testing.T) {
	t.Parallel()

	subscribe(t, 3)
}

func testSubscribeLogs(t *testing.T, hub *Hub, payload any) {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match_urlpattern=https://example.com/reviews/:id", nil).WithContext(ctx)
	req.AddCookie(&http.Cookie{Name: defaultCookieName, Value: createDummySubscriberJWTWithDetails(t, payload, TopicMatcher{Type: MatcherTypeURLPattern, Pattern: "https://example.com/reviews/:id"})})

	w := &responseTester{
		expectedStatusCode: http.StatusOK,
		expectedBody:       ":\n",
		tb:                 t,
		cancel:             cancel,
	}

	hub.SubscribeHandler(w, req)
}

func TestSubscribeWithLogLevelDebug(t *testing.T) {
	t.Parallel()

	payload := map[string]any{
		"bar": "baz",
		"foo": "bar",
	}

	var buf bytes.Buffer

	opts := slog.HandlerOptions{Level: slog.LevelDebug}
	logger := slog.New(slog.NewTextHandler(&buf, &opts))

	testSubscribeLogs(t, createDummy(
		t,
		WithLogger(logger),
	), payload)

	assert.Contains(t, buf.String(), "baz")
}

func TestSubscribeLogLevelInfo(t *testing.T) {
	t.Parallel()

	payload := map[string]any{
		"bar": "baz",
		"foo": "bar",
	}

	var buf bytes.Buffer

	opts := slog.HandlerOptions{Level: slog.LevelInfo}
	logger := slog.New(slog.NewTextHandler(&buf, &opts))

	testSubscribeLogs(t, createDummy(
		t,
		WithLogger(logger),
	), payload)

	assert.NotContains(t, buf.String(), "baz")
}

func TestSubscribeLogAnonymousSubscriber(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer

	logger := slog.New(slog.NewJSONHandler(&buf, nil))

	h := createAnonymousDummy(t, WithLogger(logger))

	ctx, cancel := context.WithCancel(t.Context())
	req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match=https://example.com/", nil).WithContext(ctx)

	w := &responseTester{
		expectedStatusCode: http.StatusOK,
		expectedBody:       ":\n",
		tb:                 t,
		cancel:             cancel,
	}

	h.SubscribeHandler(w, req)

	assert.NotContains(t, buf.String(), "payload")
}

func TestSubscribeLogClientIP(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		opts     []Option
		expected string
		wrapped  bool
	}{
		{"remote address", nil, "192.0.2.1", false},
		{"client IP func", []Option{WithClientIPFunc(func(*http.Request) string { return "198.51.100.7" })}, "198.51.100.7", false},
		{"wrapped remote address", nil, "192.0.2.1", true},
		{"wrapped client IP func", []Option{WithClientIPFunc(func(*http.Request) string { return "198.51.100.7" })}, "198.51.100.7", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var buf bytes.Buffer

			var handler slog.Handler = slog.NewJSONHandler(&buf, nil)
			if tc.wrapped {
				handler = NewSlogHandler(handler)
			}

			h := createAnonymousDummy(t, append(tc.opts, WithLogger(slog.New(handler)))...)

			ctx, cancel := context.WithCancel(t.Context())
			req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match=https://example.com/", nil).WithContext(ctx)

			h.SubscribeHandler(&responseTester{expectedStatusCode: http.StatusOK, expectedBody: ":\n", tb: t, cancel: cancel}, req)

			logged := map[string]string{}

			for line := range strings.Lines(buf.String()) {
				var entry struct {
					Msg        string              `json:"msg"`
					ClientIP   string              `json:"client_ip"`
					Subscriber struct{ ID string } `json:"subscriber"`
				}

				require.NoError(t, json.Unmarshal([]byte(line), &entry))

				if entry.Msg == "New subscriber" || entry.Msg == "Subscriber disconnected" {
					assert.Equal(t, 1, strings.Count(line, `"subscriber":`))
					assert.NotEmpty(t, entry.Subscriber.ID)

					logged[entry.Msg] = entry.ClientIP
				}
			}

			assert.Equal(t, map[string]string{"New subscriber": tc.expected, "Subscriber disconnected": tc.expected}, logged)
		})
	}
}

func TestUnsubscribe(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		hub := createAnonymousDummy(t)

		s, _ := hub.transport.(*LocalTransport)
		assert.Equal(t, 0, s.subscribers.Len())
		ctx, cancel := context.WithCancel(t.Context())

		go func() {
			req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match=https://example.com/books/1", nil).WithContext(ctx)
			hub.SubscribeHandler(newSubscribeRecorder(), req)
			assert.Equal(t, 0, s.subscribers.Len())
			s.subscribers.Walk(0, func(s *LocalSubscriber) bool {
				_, ok := <-s.out
				assert.False(t, ok)

				return true
			})
		}()

		for {
			s.RLock()
			notEmpty := s.subscribers.Len() != 0
			s.RUnlock()

			if notEmpty {
				break
			}
		}

		cancel()
		synctest.Wait()
	})
}

func TestSubscribePrivate(t *testing.T) {
	t.Parallel()

	hub := createDummy(t)
	s, _ := hub.transport.(*LocalTransport)
	ctx := t.Context()

	go func() {
		for {
			s.RLock()
			empty := s.subscribers.Len() == 0
			s.RUnlock()

			if empty {
				continue
			}

			_ = hub.transport.Dispatch(ctx, &Update{
				Topics: []string{"https://example.com/reviews/21"},
				Data:   "Foo", ID: "a",
				Private: true,
			})
			_ = hub.transport.Dispatch(ctx, &Update{
				Topics: []string{"https://example.com/reviews/22"},
				Data:   "Hello World", ID: "b", Type: "test",
				Private: true,
			})
			_ = hub.transport.Dispatch(ctx, &Update{
				Topics: []string{"https://example.com/reviews/23"},
				Data:   "Great", ID: "c", Retry: 1,
				Private: true,
			})

			return
		}
	}()

	ctx, cancel := context.WithCancel(t.Context())
	req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match_urlpattern=https://example.com/reviews/:id", nil).WithContext(ctx)
	req.AddCookie(&http.Cookie{Name: defaultCookieName, Value: createDummyAuthorizedJWT(roleSubscriber, []string{"https://example.com/reviews/22", "https://example.com/reviews/23"})})

	w := &responseTester{
		expectedStatusCode: http.StatusOK,
		expectedBody:       ":\nevent: test\nid: b\ndata: Hello World\n\nretry: 1\nid: c\ndata: Great\n\n",
		tb:                 t,
		cancel:             cancel,
	}

	hub.SubscribeHandler(w, req)
}

func TestSubscriptionEvents(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		hub := createDummy(t, WithSubscriptions())

		ctx1, cancel1 := context.WithCancel(t.Context())
		t.Cleanup(cancel1)

		ctx2, cancel2 := context.WithCancel(t.Context())
		t.Cleanup(cancel2)

		var wg sync.WaitGroup

		wg.Go(func() {
			// Authorized to receive connection events
			req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match_urlpattern=/.well-known/mercure/subscriptions/*", nil).WithContext(ctx1)
			req.AddCookie(&http.Cookie{Name: defaultCookieName, Value: createDummySubscriberJWTWithDetails(t, struct {
				Foo string `json:"foo"`
			}{Foo: "bar"}, TopicMatcher{Type: MatcherTypeURLPattern, Pattern: "/.well-known/mercure/subscriptions/*"})})

			w := newSubscribeRecorder()
			hub.SubscribeHandler(w, req)

			resp := w.Result()

			t.Cleanup(func() {
				_ = resp.Body.Close()
			})

			body, _ := io.ReadAll(resp.Body)

			assert.Equal(t, http.StatusOK, resp.StatusCode)

			bodyContent := string(body)
			assert.Contains(t, bodyContent, "event: mercure\n")

			subs := sseSubscriptions(t, bodyContent)
			require.NotEmpty(t, subs)

			var announced, withdrawn []subscription

			for _, sub := range subs {
				if sub.Active {
					announced = append(announced, sub)
				} else {
					withdrawn = append(withdrawn, sub)
				}
			}

			assert.NotEmpty(t, announced, "no subscription was announced")
			assert.NotEmpty(t, withdrawn, "the disconnection was never announced")

			for _, sub := range subs {
				assert.Equal(t, "subscription", sub.Type)
				assert.Regexp(t, `^urn:uuid:`, sub.Subscriber)
			}

			i := slices.IndexFunc(subs, func(sub subscription) bool { return sub.Match == "https://example.com" })
			require.GreaterOrEqual(t, i, 0, "no event described the example.com subscription")

			assert.Equal(t, string(MatcherTypeExact), subs[i].MatchType)
			assert.Regexp(t, `^/\.well-known/mercure/subscriptions/exact/https%3A%2F%2Fexample\.com/`, subs[i].ID)
			assert.Equal(t, map[string]any{"foo": "bar"}, subs[i].Payload)
		})

		wg.Go(func() {
			// Not authorized to receive connection events
			req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match_urlpattern=/.well-known/mercure/subscriptions/:match_type/:match/:subscriber", nil).WithContext(ctx2)
			req.AddCookie(&http.Cookie{Name: defaultCookieName, Value: createDummyAuthorizedJWT(roleSubscriber, []string{})})

			w := newSubscribeRecorder()
			hub.SubscribeHandler(w, req)

			resp := w.Result()

			t.Cleanup(func() {
				_ = resp.Body.Close()
			})

			body, _ := io.ReadAll(resp.Body)

			assert.Equal(t, http.StatusOK, resp.StatusCode)
			assert.Equal(t, ":\n", string(body))
		})

		wg.Go(func() {
			// Both subscribers above are registered once they are durably
			// blocked waiting for updates.
			synctest.Wait()

			ctx, cancelRequest2 := context.WithCancel(t.Context())
			req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match=https://example.com", nil).WithContext(ctx)
			req.AddCookie(&http.Cookie{Name: defaultCookieName, Value: createDummyAuthorizedJWT(roleSubscriber, []string{"https://example.com"})})

			w := &responseTester{
				expectedStatusCode: http.StatusOK,
				expectedBody:       ":\n",
				tb:                 t,
				cancel:             cancelRequest2,
			}
			hub.SubscribeHandler(w, req)

			// This subscriber is gone; wait for the resulting "active": false
			// update to reach the subscriber above before tearing it down.
			synctest.Wait()

			cancel2()
			cancel1()
		})

		wg.Wait()
	})
}

func TestSubscribeAll(t *testing.T) {
	t.Parallel()

	hub := createDummy(t)
	s, _ := hub.transport.(*LocalTransport)
	ctx := t.Context()

	go func() {
		for {
			s.RLock()
			empty := s.subscribers.Len() == 0
			s.RUnlock()

			if empty {
				continue
			}

			_ = hub.transport.Dispatch(ctx, &Update{
				Topics: []string{"https://example.com/reviews/21"},
				Data:   "Foo", ID: "a",
				Private: true,
			})
			_ = hub.transport.Dispatch(ctx, &Update{
				Topics: []string{"https://example.com/reviews/22"},
				Data:   "Hello World", ID: "b", Type: "test",
				Private: true,
			})

			return
		}
	}()

	ctx, cancel := context.WithCancel(t.Context())
	req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match_urlpattern=https://example.com/reviews/:id", nil).WithContext(ctx)
	req.Header.Add("Authorization", bearerPrefix+createDummyAuthorizedJWT(roleSubscriber, []string{"random", "*"}))

	w := &responseTester{
		expectedStatusCode: http.StatusOK,
		expectedBody:       ":\nid: a\ndata: Foo\n\nevent: test\nid: b\ndata: Hello World\n\n",
		tb:                 t,
		cancel:             cancel,
	}

	hub.SubscribeHandler(w, req)
}

func TestSendMissedEvents(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		transport := createBoltTransport(t, 0, 0)
		ctx := t.Context()

		hub := createAnonymousDummy(t, WithLogger(transport.logger), WithTransport(transport))

		require.NoError(t, transport.Dispatch(ctx, &Update{
			Topics: []string{"https://example.com/foos/a"},
			ID:     "a",
			Data:   "d1",
		}))
		require.NoError(t, transport.Dispatch(ctx, &Update{
			Topics: []string{"https://example.com/foos/b"},
			ID:     "b",
			Data:   "d2",
		}))

		go func() {
			ctx, cancel := context.WithCancel(t.Context())
			req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match_urlpattern=https://example.com/foos/:id&last_event_id=a", nil).WithContext(ctx)

			w := &responseTester{
				expectedStatusCode: http.StatusOK,
				expectedBody:       ":\nid: b\ndata: d2\n\n",
				tb:                 t,
				cancel:             cancel,
			}

			hub.SubscribeHandler(w, req)
		}()

		go func() {
			ctx, cancel := context.WithCancel(t.Context())
			req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match_urlpattern=https://example.com/foos/:id", nil).WithContext(ctx)
			req.Header.Add("Last-Event-ID", "a")

			w := &responseTester{
				expectedStatusCode: http.StatusOK,
				expectedBody:       ":\nid: b\ndata: d2\n\n",
				tb:                 t,
				cancel:             cancel,
			}

			hub.SubscribeHandler(w, req)
		}()

		synctest.Wait()
	})
}

// flushRecorder records the body sent so far at each flush.
type flushRecorder struct {
	*httptest.ResponseRecorder

	flushes  []string
	expected string
	cancel   context.CancelFunc
}

func (r *flushRecorder) SetWriteDeadline(time.Time) error {
	return nil
}

func (r *flushRecorder) Flush() {
	r.flushes = append(r.flushes, r.Body.String())

	if r.Body.String() == r.expected {
		r.cancel()
	}
}

func TestSubscribeCoalescesQueuedUpdates(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		transport := createBoltTransport(t, 0, 0)
		hub := createAnonymousDummy(t, WithLogger(transport.logger), WithTransport(transport))

		for _, id := range []string{"a", "b", "c"} {
			require.NoError(t, transport.Dispatch(t.Context(), &Update{
				Topics: []string{"https://example.com/foos/" + id},
				ID:     id,
				Data:   id,
			}))
		}

		ctx, cancel := context.WithCancel(t.Context())
		req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match_urlpattern=https://example.com/foos/:id&last_event_id=earliest", nil).WithContext(ctx)

		const body = ":\nid: a\ndata: a\n\nid: b\ndata: b\n\nid: c\ndata: c\n\n"

		w := &flushRecorder{ResponseRecorder: httptest.NewRecorder(), expected: body, cancel: cancel}
		hub.SubscribeHandler(w, req)

		// The replayed updates are queued when the stream starts: one flush sends them all.
		assert.Equal(t, []string{":\n", body}, w.flushes)
	})
}

// 1.x clients served by a hub in compatibility mode get only the 1.x field.
func TestSendMissedEventsModernClientInCompatMode(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		transport := createBoltTransport(t, 0, 0)
		ctx := t.Context()

		hub := createAnonymousDummy(t, WithLogger(transport.logger), WithTransport(transport), WithProtocolVersionCompatibility(7))

		require.NoError(t, transport.Dispatch(ctx, &Update{
			Topics: []string{"https://example.com/foos/a"},
			ID:     "a",
			Data:   "d1",
		}))
		require.NoError(t, transport.Dispatch(ctx, &Update{
			Topics: []string{"https://example.com/foos/b"},
			ID:     "b",
			Data:   "d2",
		}))

		for _, tc := range []struct{ query, header string }{
			{query: "&last_event_id=a"},
			{header: "a"},
		} {
			go func() {
				ctx, cancel := context.WithCancel(t.Context())
				req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match_urlpattern=https://example.com/foos/:id"+tc.query, nil).WithContext(ctx)

				if tc.header != "" {
					req.Header.Set("Last-Event-ID", tc.header)
				}

				w := &responseTester{
					header:             http.Header{},
					expectedStatusCode: http.StatusOK,
					expectedBody:       ":\nid: b\ndata: d2\n\n",
					tb:                 t,
					cancel:             cancel,
				}

				hub.SubscribeHandler(w, req)
				assert.Equal(t, "a", w.Header().Get("Mercure-Last-Event-ID"))
				assert.NotContains(t, w.Header(), "Last-Event-Id")
			}()
		}

		synctest.Wait()

		// A 0.x cursor beside 1.x matchers makes the protocol version ambiguous.
		for _, query := range []string{"&lastEventID=a", "&Last-Event-ID=a"} {
			req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match_urlpattern=https://example.com/foos/:id"+query, nil)
			w := httptest.NewRecorder()
			hub.SubscribeHandler(w, req)

			assert.Equal(t, http.StatusBadRequest, w.Code, query)
		}
	})
}

func TestLegacyLastEventIDQueryParameterIgnoredInModernMode(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		transport := createBoltTransport(t, 0, 0)
		ctx := t.Context()

		hub := createAnonymousDummy(t, WithLogger(transport.logger), WithTransport(transport))

		require.NoError(t, transport.Dispatch(ctx, &Update{
			Topics: []string{"https://example.com/foos/a"},
			ID:     "a",
			Data:   "d1",
		}))

		go func() {
			ctx, cancel := context.WithCancel(t.Context())
			req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match_urlpattern=https://example.com/foos/:id&lastEventID=earliest", nil).WithContext(ctx)

			w := &responseTester{
				header:             http.Header{},
				expectedStatusCode: http.StatusOK,
				expectedBody:       ":\n",
				tb:                 t,
				cancel:             cancel,
			}

			hub.SubscribeHandler(w, req)
			assert.Empty(t, w.Header().Get("Mercure-Last-Event-ID"))
			assert.Empty(t, w.Header().Get("Last-Event-ID"))
		}()

		synctest.Wait()
	})
}

func TestSendAllEvents(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		transport := createBoltTransport(t, 0, 0)
		hub := createAnonymousDummy(t, WithTransport(transport))
		ctx := t.Context()

		require.NoError(t, transport.Dispatch(ctx, &Update{
			Topics: []string{"https://example.com/foos/a"},
			ID:     "a",
			Data:   "d1",
		}))
		require.NoError(t, transport.Dispatch(ctx, &Update{
			Topics: []string{"https://example.com/foos/b"},
			ID:     "b",
			Data:   "d2",
		}))

		go func() {
			ctx, cancel := context.WithCancel(t.Context())
			req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match_urlpattern=https://example.com/foos/:id&last_event_id="+EarliestLastEventID, nil).WithContext(ctx)

			w := &responseTester{
				header:             http.Header{},
				expectedStatusCode: http.StatusOK,
				expectedBody:       ":\nid: a\ndata: d1\n\nid: b\ndata: d2\n\n",
				tb:                 t,
				cancel:             cancel,
			}

			hub.SubscribeHandler(w, req)
		}()

		go func() {
			ctx, cancel := context.WithCancel(t.Context())
			req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match_urlpattern=https://example.com/foos/:id", nil).WithContext(ctx)
			req.Header.Add("Last-Event-ID", EarliestLastEventID)

			w := &responseTester{
				header:             http.Header{},
				expectedStatusCode: http.StatusOK,
				expectedBody:       ":\nid: a\ndata: d1\n\nid: b\ndata: d2\n\n",
				tb:                 t,
				cancel:             cancel,
			}

			hub.SubscribeHandler(w, req)
		}()

		synctest.Wait()
	})
}

func TestUnknownLastEventID(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		transport := createBoltTransport(t, 0, 0)
		hub := createAnonymousDummy(t, WithLogger(transport.logger), WithTransport(transport))

		require.NoError(t, transport.Dispatch(t.Context(), &Update{
			Topics: []string{"https://example.com/foos/a"},
			ID:     "a",
			Data:   "d1",
		}))

		ctx := t.Context()

		go func(ctx context.Context) {
			c, cancel := context.WithCancel(ctx)
			req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match_urlpattern=https://example.com/foos/:id&last_event_id=unknown", nil).WithContext(c)

			w := &responseTester{
				header:             http.Header{},
				expectedStatusCode: http.StatusOK,
				expectedBody:       ":\nid: b\ndata: d2\n\n",
				tb:                 t,
				cancel:             cancel,
			}

			hub.SubscribeHandler(w, req)
			// "unknown" is not in the history, so nothing was replayed and the
			// cursor is the reserved "earliest", not the newest id in history.
			assert.Equal(t, EarliestLastEventID, w.Header().Get("Mercure-Last-Event-ID"))
		}(ctx)

		go func(ctx context.Context) {
			c, cancel := context.WithCancel(ctx)
			req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match_urlpattern=https://example.com/foos/:id", nil).WithContext(c)
			req.Header.Add("Last-Event-ID", "unknown")

			w := &responseTester{
				header:             http.Header{},
				expectedStatusCode: http.StatusOK,
				expectedBody:       ":\nid: b\ndata: d2\n\n",
				tb:                 t,
				cancel:             cancel,
			}

			hub.SubscribeHandler(w, req)
			// "unknown" is not in the history, so nothing was replayed and the
			// cursor is the reserved "earliest", not the newest id in history.
			assert.Equal(t, EarliestLastEventID, w.Header().Get("Mercure-Last-Event-ID"))
		}(ctx)

		for {
			transport.RLock()
			done := transport.subscribers.Len() == 2
			transport.RUnlock()

			if done {
				break
			}
		}

		require.NoError(t, transport.Dispatch(ctx, &Update{
			Topics: []string{"https://example.com/foos/b"},
			ID:     "b",
			Data:   "d2",
		}))

		synctest.Wait()
	})
}

func TestUnknownLastEventIDDoesNotLeakPrivateEventID(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		transport := createBoltTransport(t, 0, 0)
		hub := createAnonymousDummy(t, WithLogger(transport.logger), WithTransport(transport))

		// Public event the anonymous subscriber is authorized to read.
		require.NoError(t, transport.Dispatch(t.Context(), &Update{
			Topics: []string{"https://example.com/foos/a"},
			ID:     "a", Data: "d1",
		}))
		// Private event the anonymous subscriber is NOT authorized to
		// read. Its id must not appear in the Last-Event-ID response.
		require.NoError(t, transport.Dispatch(t.Context(), &Update{
			Topics:  []string{"https://example.com/foos/b"},
			Private: true,
			ID:      "b", Data: "secret",
		}))

		ctx := t.Context()

		go func(ctx context.Context) {
			c, cancel := context.WithCancel(ctx)
			req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match_urlpattern=https://example.com/foos/:id&last_event_id=unknown", nil).WithContext(c)

			w := &responseTester{
				header:             http.Header{},
				expectedStatusCode: http.StatusOK,
				expectedBody:       ":\nid: c\ndata: d3\n\n",
				tb:                 t,
				cancel:             cancel,
			}

			hub.SubscribeHandler(w, req)

			cursor := w.Header().Get("Mercure-Last-Event-ID")
			// The private "b" must not leak, even though it is the most
			// recent in-history event. Nothing was replayed either, since
			// "unknown" is not in the history, so the cursor is the reserved
			// "earliest" rather than the authorized "a" — which the
			// subscriber never received.
			assert.NotEqual(t, "b", cursor)
			assert.Equal(t, EarliestLastEventID, cursor)
		}(ctx)

		for {
			transport.RLock()
			done := transport.subscribers.Len() == 1
			transport.RUnlock()

			if done {
				break
			}
		}

		require.NoError(t, transport.Dispatch(ctx, &Update{
			Topics: []string{"https://example.com/foos/c"},
			ID:     "c", Data: "d3",
		}))

		synctest.Wait()
	})
}

func TestUnknownLastEventIDEmptyHistory(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		transport := createBoltTransport(t, 0, 0)
		hub := createAnonymousDummy(t, WithTransport(transport))

		ctx := t.Context()

		go func() {
			ctx, cancel := context.WithCancel(ctx)
			req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match_urlpattern=https://example.com/foos/:id&last_event_id=unknown", nil).WithContext(ctx)

			w := &responseTester{
				header:             http.Header{},
				expectedStatusCode: http.StatusOK,
				expectedBody:       ":\nid: b\ndata: d2\n\n",
				tb:                 t,
				cancel:             cancel,
			}

			hub.SubscribeHandler(w, req)
			assert.Equal(t, EarliestLastEventID, w.Header().Get("Mercure-Last-Event-ID"))
		}()

		go func() {
			ctx, cancel := context.WithCancel(ctx)
			req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match_urlpattern=https://example.com/foos/:id", nil).WithContext(ctx)
			req.Header.Add("Last-Event-ID", "unknown")

			w := &responseTester{
				header:             http.Header{},
				expectedStatusCode: http.StatusOK,
				expectedBody:       ":\nid: b\ndata: d2\n\n",
				tb:                 t,
				cancel:             cancel,
			}

			hub.SubscribeHandler(w, req)
			assert.Equal(t, EarliestLastEventID, w.Header().Get("Mercure-Last-Event-ID"))
		}()

		for {
			transport.RLock()
			done := transport.subscribers.Len() == 2
			transport.RUnlock()

			if done {
				break
			}
		}

		require.NoError(t, transport.Dispatch(ctx, &Update{
			Topics: []string{"https://example.com/foos/b"},
			ID:     "b",
			Data:   "d2",
		}))

		synctest.Wait()
	})
}

// A present-but-empty last_event_id still gets a Mercure-Last-Event-ID
// response field, as the protocol requires whenever the parameter is present.
func TestEmptyLastEventIDGetsResponseHeader(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		hub := createAnonymousDummy(t)
		transport, _ := hub.transport.(*LocalTransport)

		ctx := t.Context()

		go func() {
			ctx, cancel := context.WithCancel(ctx)
			req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match=https://example.com/foo&last_event_id=", nil).WithContext(ctx)

			w := &responseTester{
				header:             http.Header{},
				expectedStatusCode: http.StatusOK,
				expectedBody:       ":\nid: e1\ndata: d\n\n",
				tb:                 t,
				cancel:             cancel,
			}

			hub.SubscribeHandler(w, req)
			assert.Equal(t, EarliestLastEventID, w.Header().Get("Mercure-Last-Event-ID"))
		}()

		for {
			transport.RLock()
			done := transport.subscribers.Len() == 1
			transport.RUnlock()

			if done {
				break
			}
		}

		require.NoError(t, transport.Dispatch(ctx, &Update{
			Topics: []string{"https://example.com/foo"},
			ID:     "e1", Data: "d",
		}))

		synctest.Wait()
	})
}

func TestSubscribeHeartbeat(t *testing.T) {
	hub := createAnonymousDummy(t, WithHeartbeat(5*time.Millisecond))
	s, _ := hub.transport.(*LocalTransport)
	ctx := t.Context()

	go func() {
		for {
			s.RLock()
			empty := s.subscribers.Len() == 0
			s.RUnlock()

			if empty {
				continue
			}

			_ = hub.transport.Dispatch(ctx, &Update{
				Topics: []string{"https://example.com/books/1"},
				Data:   "Hello World", ID: "b",
			})

			return
		}
	}()

	ctx, cancel := context.WithCancel(ctx)
	req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match=https://example.com/books/1&match_urlpattern=https://example.com/reviews/:id", nil).WithContext(ctx)

	w := &responseTester{
		expectedStatusCode: http.StatusOK,
		expectedBody:       ":\nid: b\ndata: Hello World\n\n:\n",
		tb:                 t,
		cancel:             cancel,
	}

	hub.SubscribeHandler(w, req)
}

func TestSubscribeExpires(t *testing.T) {
	t.Parallel()

	hub := createAnonymousDummy(t, WithWriteTimeout(0), WithDispatchTimeout(0), WithHeartbeat(500*time.Millisecond))
	token := jwt.New(jwt.SigningMethodHS256)
	token.Header["typ"] = atJWTType
	token.Claims = &claims{
		Issuer:               testIssuer,
		Audience:             jwt.ClaimStrings{testResourceIdentifier},
		ExpiresAt:            jwt.NewNumericDate(time.Now().Add(time.Second)),
		AuthorizationDetails: subscribeDetailsFromMatchers(nil, TopicMatcher{Type: MatcherTypeExact, Pattern: "*"}),
	}

	signedString, err := token.SignedString([]byte("subscriber"))
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match=foo", nil)
	req.Header.Add("Authorization", bearerPrefix+signedString)

	w := newSubscribeRecorder()
	hub.SubscribeHandler(w, req)

	resp := w.Result()

	t.Cleanup(func() {
		require.NoError(t, resp.Body.Close())
	})

	assert.Equal(t, 200, resp.StatusCode)
}

func BenchmarkSubscribe(b *testing.B) {
	for b.Loop() {
		subscribe(b, 1000)
	}
}

// hubShutdownTestHub builds a hub with a caller-controlled context so tests
// can cancel the hub independently of the subscriber's request context.
func hubShutdownTestHub(ctx context.Context, tb testing.TB, writeTimeout time.Duration) *Hub {
	tb.Helper()

	tms, err := NewTopicMatcherStore(0)
	require.NoError(tb, err)

	h, err := NewHub(ctx,
		WithAnonymous(),
		WithIssuers([]Issuer{{
			Identifier: testIssuer,
			Publisher:  Static{Key: []byte("publisher"), Algorithm: jwt.SigningMethodHS256.Name},
			Subscriber: Static{Key: []byte("subscriber"), Algorithm: jwt.SigningMethodHS256.Name},
		}}),
		WithResourceIdentifier(testResourceIdentifier),
		WithTopicMatcherStore(tms),
		WithWriteTimeout(writeTimeout),
	)
	require.NoError(tb, err)

	return h
}

func hubDrainTestHub(ctx context.Context, tb testing.TB, writeTimeout, drainTimeout time.Duration, options ...Option) *Hub {
	tb.Helper()

	tms, err := NewTopicMatcherStore(0)
	require.NoError(tb, err)

	h, err := NewHub(ctx, append([]Option{
		WithAnonymous(),
		WithIssuers([]Issuer{{
			Identifier: testIssuer,
			Publisher:  Static{Key: []byte("publisher"), Algorithm: jwt.SigningMethodHS256.Name},
			Subscriber: Static{Key: []byte("subscriber"), Algorithm: jwt.SigningMethodHS256.Name},
		}}),
		WithResourceIdentifier(testResourceIdentifier),
		WithTopicMatcherStore(tms),
		WithWriteTimeout(writeTimeout),
		WithDrainTimeout(drainTimeout),
	}, options...)...)
	require.NoError(tb, err)

	return h
}

// TestShutdownKeepsSubscribersWhenWriteTimeoutEnabled verifies the graceful
// drain contract: when the hub context is cancelled (Caddy stopping, pod
// SIGTERM, ...) and writeTimeout is set, subscribers stay connected until
// their per-connection disconnection timer fires or the client disconnects.
func TestShutdownKeepsSubscribersWhenWriteTimeoutEnabled(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		hubCtx, cancelHub := context.WithCancel(t.Context())
		hub := hubShutdownTestHub(hubCtx, t, 5*time.Minute)
		transport, _ := hub.transport.(*LocalTransport)

		go func() {
			req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match=https://example.com/books/1", nil).WithContext(t.Context())
			hub.SubscribeHandler(newSubscribeRecorder(), req)
		}()

		waitSubscribers(t, transport, 1)

		// Simulate hub shutdown.
		cancelHub()
		synctest.Wait()

		transport.RLock()
		n := transport.subscribers.Len()
		transport.RUnlock()
		assert.Equal(t, 1, n, "subscriber must stay connected when writeTimeout is set; disconnect timer is the drain mechanism")
	})
}

// TestShutdownClosesSubscribersWhenWriteTimeoutDisabled covers the escape
// hatch: with writeTimeout == 0 there is no per-connection disconnect timer,
// so the hub context cancel must still terminate subscribers — otherwise
// http.Server.Shutdown would hang forever on active handlers.
func TestShutdownClosesSubscribersWhenWriteTimeoutDisabled(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		hubCtx, cancelHub := context.WithCancel(t.Context())
		hub := hubShutdownTestHub(hubCtx, t, 0)
		transport, _ := hub.transport.(*LocalTransport)

		go func() {
			req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match=https://example.com/books/1", nil).WithContext(t.Context())
			hub.SubscribeHandler(newSubscribeRecorder(), req)
		}()

		waitSubscribers(t, transport, 1)

		cancelHub()
		synctest.Wait()

		transport.RLock()
		n := transport.subscribers.Len()
		transport.RUnlock()
		assert.Equal(t, 0, n, "subscriber must exit on hub shutdown when writeTimeout is 0")
	})
}

func TestDrainDeadline(t *testing.T) {
	t.Parallel()

	for _, window := range []time.Duration{
		time.Nanosecond, time.Millisecond, time.Second, 5 * time.Minute, 20 * time.Minute,
	} {
		for range 1000 {
			d := drainDeadline(window)
			assert.Positive(t, d, "drain deadline must be strictly positive")
			assert.LessOrEqual(t, d, window, "drain deadline must not exceed the window")
		}
	}
}

func TestDrainDisconnectionTime(t *testing.T) {
	t.Parallel()

	now := time.Now()

	for _, tc := range []struct {
		name           string
		existing       time.Time
		offset         time.Duration
		wantReschedule bool
		want           time.Time
	}{
		{name: "no existing deadline reschedules", existing: time.Time{}, offset: 5 * time.Minute, wantReschedule: true, want: now.Add(5 * time.Minute)},
		{name: "existing later than drain reschedules sooner", existing: now.Add(20 * time.Minute), offset: 5 * time.Minute, wantReschedule: true, want: now.Add(5 * time.Minute)},
		{name: "existing sooner than drain is kept", existing: now.Add(time.Minute), offset: 5 * time.Minute, wantReschedule: false, want: now.Add(time.Minute)},
		{name: "existing equal to drain is kept", existing: now.Add(5 * time.Minute), offset: 5 * time.Minute, wantReschedule: false, want: now.Add(5 * time.Minute)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, reschedule := drainDisconnectionTime(now, tc.existing, tc.offset)
			assert.Equal(t, tc.wantReschedule, reschedule)
			assert.Equal(t, tc.want, got)
		})
	}
}

// A drain must finish within drainTimeout, not the longer writeTimeout.
func TestDrainReschedulesWithinDrainWindow(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		const (
			writeTimeout = 20 * time.Minute
			drainTimeout = 5 * time.Minute
		)

		hub := hubDrainTestHub(t.Context(), t, writeTimeout, drainTimeout)
		transport, _ := hub.transport.(*LocalTransport)

		for range 2 {
			go func() {
				req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match=https://example.com/books/1", nil).WithContext(t.Context())
				hub.SubscribeHandler(newSubscribeRecorder(), req)
			}()
		}

		waitSubscribers(t, transport, 2)

		hub.Drain()

		time.Sleep(drainTimeout + time.Second)
		synctest.Wait()

		transport.RLock()
		n := transport.subscribers.Len()
		transport.RUnlock()
		assert.Equal(t, 0, n, "subscribers must drain within drainTimeout, not writeTimeout")
	})
}

// A reload cancels the hub context without draining, so it must stay reconnect-free.
func TestDrainDoesNotDisconnectOnReload(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		hubCtx, cancelHub := context.WithCancel(t.Context())
		hub := hubDrainTestHub(hubCtx, t, 20*time.Minute, 5*time.Minute)
		transport, _ := hub.transport.(*LocalTransport)

		go func() {
			req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match=https://example.com/books/1", nil).WithContext(t.Context())
			hub.SubscribeHandler(newSubscribeRecorder(), req)
		}()

		waitSubscribers(t, transport, 1)

		// Reload: the hub context is cancelled, but Drain is not called.
		cancelHub()
		synctest.Wait()

		transport.RLock()
		n := transport.subscribers.Len()
		transport.RUnlock()
		assert.Equal(t, 1, n, "context cancel without Drain must not drain: drain is stop-only")
	})
}

// A connection without a deadline still drains, through a timer armed by the drain.
func TestDrainWithoutWriteTimeout(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		const drainTimeout = 3 * time.Minute

		hub := hubDrainTestHub(t.Context(), t, 0, drainTimeout)
		transport, _ := hub.transport.(*LocalTransport)

		go func() {
			req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match=https://example.com/books/1", nil).WithContext(t.Context())
			hub.SubscribeHandler(newSubscribeRecorder(), req)
		}()

		waitSubscribers(t, transport, 1)

		hub.Drain()
		time.Sleep(drainTimeout + time.Second)
		synctest.Wait()

		transport.RLock()
		n := transport.subscribers.Len()
		transport.RUnlock()
		assert.Equal(t, 0, n, "drain must arm a disconnection timer even when writeTimeout is 0")
	})
}

// Without a deadline, a reload must still close the connection, or Shutdown would hang.
func TestDrainReloadWithoutWriteTimeoutStillExits(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		hubCtx, cancelHub := context.WithCancel(t.Context())
		hub := hubDrainTestHub(hubCtx, t, 0, 5*time.Minute)
		transport, _ := hub.transport.(*LocalTransport)

		go func() {
			req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match=https://example.com/books/1", nil).WithContext(t.Context())
			hub.SubscribeHandler(newSubscribeRecorder(), req)
		}()

		waitSubscribers(t, transport, 1)

		// Reload: context cancelled, Drain not called.
		cancelHub()
		synctest.Wait()

		transport.RLock()
		n := transport.subscribers.Len()
		transport.RUnlock()
		assert.Equal(t, 0, n, "writeTimeout==0 connection must exit on reload via the escape hatch")
	})
}

// syncDeadlineRecorder records socket write deadlines set by the handler goroutine.
type syncDeadlineRecorder struct {
	*httptest.ResponseRecorder

	mu        sync.Mutex
	deadlines []time.Time
}

func (r *syncDeadlineRecorder) SetWriteDeadline(deadline time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.deadlines = append(r.deadlines, deadline)

	return nil
}

func (r *syncDeadlineRecorder) last() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.deadlines[len(r.deadlines)-1]
}

// A write blocked on a stalled client must not outlive the drain, even with dispatch_timeout 0.
func TestDrainShortensSocketWriteDeadline(t *testing.T) {
	t.Parallel()

	for _, writeTimeout := range []time.Duration{0, 20 * time.Minute} {
		t.Run(writeTimeout.String(), func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				const drainTimeout = 5 * time.Minute

				hub := hubDrainTestHub(t.Context(), t, writeTimeout, drainTimeout, WithDispatchTimeout(0))
				transport, _ := hub.transport.(*LocalTransport)
				w := &syncDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}

				go func() {
					req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match=https://example.com/books/1", nil).WithContext(t.Context())
					hub.SubscribeHandler(w, req)
				}()

				waitSubscribers(t, transport, 1)

				hub.Drain()
				synctest.Wait()

				deadline := w.last()
				assert.False(t, deadline.IsZero(), "drain must set a socket write deadline")
				assert.False(t, deadline.After(time.Now().Add(drainTimeout)), "socket write deadline must fall within the drain window")

				time.Sleep(drainTimeout)
				synctest.Wait()
			})
		})
	}
}

// The drain only shortens deadlines: the dispatch margin it adds must not push the socket deadline past the token exp.
func TestDrainDoesNotExtendPastTokenExpiry(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		hub := hubDrainTestHub(t.Context(), t, 0, 2*time.Second, WithDispatchTimeout(5*time.Second))
		transport, _ := hub.transport.(*LocalTransport)
		w := &syncDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}

		exp := time.Now().Add(3 * time.Second)
		token := jwt.New(jwt.SigningMethodHS256)
		token.Header["typ"] = atJWTType
		token.Claims = &claims{
			Issuer:               testIssuer,
			Audience:             jwt.ClaimStrings{testResourceIdentifier},
			ExpiresAt:            jwt.NewNumericDate(exp),
			AuthorizationDetails: subscribeDetailsFromMatchers(nil, TopicMatcher{Type: MatcherTypeExact, Pattern: "*"}),
		}

		signedString, err := token.SignedString([]byte("subscriber"))
		require.NoError(t, err)

		go func() {
			req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match=foo", nil).WithContext(t.Context())
			req.Header.Add("Authorization", bearerPrefix+signedString)
			hub.SubscribeHandler(w, req)
		}()

		waitSubscribers(t, transport, 1)

		hub.Drain()
		synctest.Wait()

		w.mu.Lock()
		for _, d := range w.deadlines {
			assert.False(t, d.After(exp), "socket write deadline %v must not exceed the token exp %v", d, exp)
		}
		w.mu.Unlock()

		time.Sleep(3 * time.Second)
		synctest.Wait()

		transport.RLock()
		n := transport.subscribers.Len()
		transport.RUnlock()
		assert.Equal(t, 0, n, "subscriber must disconnect by the token exp")
	})
}

// The disconnection timer is armed with time.Until(disconnectionTime), so a
// disconnectionTime in the past closes the connection as soon as it opens.
// Reachable whenever the write deadline is nearer than dispatchTimeout.
func TestNewResponseControllerDisconnectionTimeStaysInTheFuture(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name            string
		writeTimeout    time.Duration
		dispatchTimeout time.Duration
		tokenExpiresIn  time.Duration
	}{
		{name: "token expiring sooner than dispatchTimeout", writeTimeout: 600 * time.Second, dispatchTimeout: 5 * time.Second, tokenExpiresIn: 2 * time.Second},
		{name: "token expiring at exactly dispatchTimeout", writeTimeout: 600 * time.Second, dispatchTimeout: 5 * time.Second, tokenExpiresIn: 5 * time.Second},
		{name: "dispatchTimeout larger than writeTimeout", writeTimeout: 5 * time.Second, dispatchTimeout: 10 * time.Second},
		{name: "healthy defaults", writeTimeout: DefaultWriteTimeout, dispatchTimeout: DefaultDispatchTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := &Hub{opt: &opt{writeTimeout: tc.writeTimeout, dispatchTimeout: tc.dispatchTimeout}}

			s := &LocalSubscriber{}
			if tc.tokenExpiresIn != 0 {
				s.Claims = &claims{
					ExpiresAt: jwt.NewNumericDate(time.Now().Add(tc.tokenExpiresIn)),
				}
			}

			rc := h.newResponseController(httptest.NewRecorder(), s)

			assert.True(t, rc.disconnectionTime.After(time.Now()),
				"disconnectionTime is %v in the past, the connection would close immediately", time.Until(rc.disconnectionTime))
			assert.False(t, rc.disconnectionTime.After(rc.writeDeadline),
				"disconnectionTime must not outlive the write deadline")
		})
	}
}

// With neither a write timeout nor a token expiry there is no deadline, so no
// disconnection timer is armed and the zero time must be preserved.
func TestNewResponseControllerNoDeadline(t *testing.T) {
	t.Parallel()

	h := &Hub{opt: &opt{writeTimeout: 0, dispatchTimeout: DefaultDispatchTimeout}}
	rc := h.newResponseController(httptest.NewRecorder(), &LocalSubscriber{})

	assert.True(t, rc.writeDeadline.IsZero())
	assert.True(t, rc.disconnectionTime.IsZero())
}

// failingRecorder fails every Write while flushing successfully, as an HTTP/3
// stream does after a write timed out halfway through a DATA frame.
type failingRecorder struct {
	*httptest.ResponseRecorder

	deadlineErr error
}

func (r *failingRecorder) SetWriteDeadline(time.Time) error {
	return r.deadlineErr
}

func (*failingRecorder) Write([]byte) (int, error) {
	return 0, os.ErrDeadlineExceeded
}

func TestWriteFailureEndsSubscriptionAtAnyLogLevel(t *testing.T) {
	t.Parallel()

	logger := slog.New(slog.DiscardHandler)
	h := &Hub{opt: &opt{logger: logger}}
	w := &failingRecorder{ResponseRecorder: httptest.NewRecorder()}
	rc := h.newResponseController(w, &LocalSubscriber{})

	assert.False(t, h.write(t.Context(), rc, "data: foo\n\n"))
}

func TestDispatchWriteDeadlineFailureEndsSubscriptionAtAnyLogLevel(t *testing.T) {
	t.Parallel()

	logger := slog.New(slog.DiscardHandler)
	h := &Hub{opt: &opt{dispatchTimeout: time.Second, logger: logger}}
	w := &failingRecorder{ResponseRecorder: httptest.NewRecorder(), deadlineErr: os.ErrDeadlineExceeded}
	rc := h.newResponseController(w, &LocalSubscriber{})

	assert.False(t, rc.setDispatchWriteDeadline(t.Context()))
}

// flakyRecorder fails the first Write, the first flush, or the
// SetWriteDeadline call numbered failDeadlineCall, and accepts every other call.
type flakyRecorder struct {
	*httptest.ResponseRecorder

	mu               sync.Mutex
	failWrite        bool
	failFlush        bool
	failDeadlineCall int
	deadlineCalls    int
}

func (r *flakyRecorder) SetWriteDeadline(time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.deadlineCalls++
	if r.deadlineCalls == r.failDeadlineCall {
		return os.ErrDeadlineExceeded
	}

	return nil
}

func (r *flakyRecorder) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.failWrite {
		r.failWrite = false

		return 0, os.ErrDeadlineExceeded
	}

	return r.ResponseRecorder.Write(p) //nolint:wrapcheck
}

func (r *flakyRecorder) FlushError() error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.failFlush {
		r.failFlush = false

		return os.ErrDeadlineExceeded
	}

	r.Flush()

	return nil
}

func (r *flakyRecorder) body() string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.Body.String()
}

// A failed operation may leave a partial frame that later successful writes would complete.
func TestFailedWriteOperationEndsSubscription(t *testing.T) {
	t.Parallel()

	for name, w := range map[string]*flakyRecorder{
		"first write":          {failWrite: true},
		"first flush":          {failFlush: true},
		"first write deadline": {failDeadlineCall: 1},
		"drain write deadline": {failDeadlineCall: 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w.ResponseRecorder = httptest.NewRecorder()

			synctest.Test(t, func(t *testing.T) {
				hub := hubDrainTestHub(t.Context(), t, 0, time.Minute,
					WithLogger(slog.New(slog.DiscardHandler)),
					WithSubscriptionLimits(SubscriptionLimits{Total: 1}),
				)
				transport, _ := hub.transport.(*LocalTransport)
				done := make(chan struct{})

				go func() {
					defer close(done)

					req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match=https://example.com/books/1", nil).WithContext(t.Context())
					hub.SubscribeHandler(w, req)
				}()

				synctest.Wait()
				hub.Drain()
				synctest.Wait()
				require.NoError(t, hub.Publish(t.Context(), &Update{Topics: []string{"https://example.com/books/1"}, Data: "after"}))
				synctest.Wait()

				assert.NotContains(t, w.body(), "after")

				select {
				case <-done:
				default:
					t.Error("the subscription must end")
				}

				transport.RLock()
				assert.Equal(t, 0, transport.subscribers.Len())
				transport.RUnlock()

				hub.subscriptionLimiter.mutex.Lock()
				assert.Equal(t, 0, hub.subscriptionLimiter.total)
				hub.subscriptionLimiter.mutex.Unlock()
			})
		})
	}
}

type deadlineRecorder struct {
	*httptest.ResponseRecorder

	deadlines []time.Time
}

func (r *deadlineRecorder) SetWriteDeadline(deadline time.Time) error {
	r.deadlines = append(r.deadlines, deadline)

	return nil
}

// Without a write deadline, a subscriber that stops reading must still be cut off by the dispatch timeout.
func TestDispatchWriteDeadlineWithoutWriteTimeout(t *testing.T) {
	t.Parallel()

	h := &Hub{opt: &opt{writeTimeout: 0, dispatchTimeout: time.Second}}
	w := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	rc := h.newResponseController(w, &LocalSubscriber{})

	require.True(t, rc.setDispatchWriteDeadline(t.Context()))
	require.Len(t, w.deadlines, 1)
	assert.WithinDuration(t, time.Now().Add(time.Second), w.deadlines[0], 100*time.Millisecond)
}

// A wrapping writer (e.g. Caddy's IdleTimeoutWriter) may replace a past
// connection deadline, so write itself must refuse to go past it.
func TestWriteRefusedPastWriteDeadline(t *testing.T) {
	t.Parallel()

	h := &Hub{opt: &opt{writeTimeout: 0, dispatchTimeout: time.Second}}
	w := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	rc := h.newResponseController(w, &LocalSubscriber{})

	rc.writeDeadline = time.Now().Add(time.Minute)
	require.True(t, h.write(t.Context(), rc, "data: before\n\n"))

	rc.writeDeadline = time.Now().Add(-time.Millisecond)
	assert.False(t, h.write(t.Context(), rc, "data: after\n\n"))
	assert.Equal(t, "data: before\n\n", w.Body.String())
}

// stalledClientWriter models a client that stopped reading, behind a wrapper
// that re-arms a long idle deadline before each write but keeps the
// handler's deadline as a ceiling, like Caddy 2.11.8.
type stalledClientWriter struct {
	*httptest.ResponseRecorder

	mu              sync.Mutex
	stalled         bool
	handlerDeadline time.Time
	failedAt        time.Time
}

func (w *stalledClientWriter) SetWriteDeadline(deadline time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.handlerDeadline = deadline

	return nil
}

func (w *stalledClientWriter) Write(p []byte) (int, error) {
	deadline := time.Now().Add(24 * time.Hour)

	w.mu.Lock()
	stalled := w.stalled

	if !w.handlerDeadline.IsZero() && w.handlerDeadline.Before(deadline) {
		deadline = w.handlerDeadline
	}
	w.mu.Unlock()

	if !stalled {
		return w.ResponseRecorder.Write(p) //nolint:wrapcheck
	}

	time.Sleep(time.Until(deadline))

	w.mu.Lock()
	w.failedAt = time.Now()
	w.mu.Unlock()

	return 0, os.ErrDeadlineExceeded
}

func (w *stalledClientWriter) stall() {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.stalled = true
}

// A write started before exp to a client that stopped reading must fail by exp.
func TestBlockedWriteEndsByTokenExpiry(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		hub := createDummy(t, WithWriteTimeout(0), WithDispatchTimeout(0))
		topics := []string{"https://example.com/books/1"}
		// The token expires in one hour.
		exp := time.Now().Add(time.Hour)
		w := &stalledClientWriter{ResponseRecorder: httptest.NewRecorder()}
		done := make(chan struct{})

		go func() {
			defer close(done)

			req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match="+topics[0], nil).WithContext(t.Context())
			req.Header.Add("Authorization", bearerPrefix+createDummyAuthorizedJWT(roleSubscriber, topics))
			hub.SubscribeHandler(w, req)
		}()

		synctest.Wait()
		w.stall()
		require.NoError(t, hub.Publish(t.Context(), &Update{Topics: topics, Data: "blocked"}))
		<-done

		w.mu.Lock()
		defer w.mu.Unlock()

		assert.False(t, w.failedAt.IsZero())
		assert.False(t, w.failedAt.After(exp))
	})
}

// A batch of queued updates is written in chunks of at most maxChunkSize
// bytes, each under its own dispatch deadline: a subscriber reading slowly but
// steadily would otherwise be cut off by a long batch.
func TestWriteUpdatesArmsDispatchDeadlinePerChunk(t *testing.T) {
	t.Parallel()

	h := &Hub{opt: &opt{writeTimeout: 0, dispatchTimeout: time.Second}}
	w := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	s := NewLocalSubscriber("", slog.Default(), &TopicMatcherStore{})
	rc := h.newResponseController(w, s)

	updates := make([]*Update, 3)
	for i := range updates {
		updates[i] = &Update{ID: strconv.Itoa(i), Data: strings.Repeat("x", maxChunkSize*2/5)}
	}

	for _, u := range updates[1:] {
		s.out <- u
	}

	require.True(t, h.writeUpdates(t.Context(), rc, s, updates[0], func() bool { return false }, false))

	var want strings.Builder
	for _, u := range updates {
		want.WriteString(u.String())
	}

	assert.Equal(t, want.String(), w.Body.String())
	assert.Empty(t, s.out)
	// The first two updates fit in one chunk, the third starts another: the default deadline is restored after each.
	assertDeadlines(t, w.deadlines, true, false, true, false)
}

// assertDeadlines checks which recorded deadlines arm the dispatch timeout and which restore the default one.
func assertDeadlines(t *testing.T, deadlines []time.Time, armed ...bool) {
	t.Helper()

	got := make([]bool, len(deadlines))
	for i, d := range deadlines {
		got[i] = !d.IsZero()
	}

	assert.Equal(t, armed, got)
}

// An update larger than a chunk is written alone, under its own dispatch deadline.
func TestWriteUpdatesWritesLargeUpdateAlone(t *testing.T) {
	t.Parallel()

	h := &Hub{opt: &opt{writeTimeout: 0, dispatchTimeout: time.Second}}
	w := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	s := NewLocalSubscriber("", slog.Default(), &TopicMatcherStore{})
	rc := h.newResponseController(w, s)

	large := &Update{ID: "b", Data: strings.Repeat("x", maxChunkSize)}
	for _, u := range []*Update{large, {ID: "c", Data: "c"}} {
		s.out <- u
	}

	require.True(t, h.writeUpdates(t.Context(), rc, s, &Update{ID: "a", Data: "a"}, func() bool { return false }, false))
	assert.Equal(t, "id: a\ndata: a\n\n"+large.String()+"id: c\ndata: c\n\n", w.Body.String())
	// Each chunk is armed, then the default deadline is restored: a, b, then c and the flush.
	assertDeadlines(t, w.deadlines, true, false, true, false, true, false)
}

// deadlineAtLogHandler records the last write deadline set when each record is logged.
type deadlineAtLogHandler struct {
	slog.Handler

	w         *deadlineRecorder
	deadlines []time.Time
}

func (h *deadlineAtLogHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *deadlineAtLogHandler) Handle(context.Context, slog.Record) error {
	h.deadlines = append(h.deadlines, h.w.deadlines[len(h.w.deadlines)-1])

	return nil
}

// Debug logs, however slow, must not run under a dispatch deadline, which resets HTTP/2 streams when it fires.
func TestWriteUpdatesLogsOutOfTheDispatchDeadline(t *testing.T) {
	t.Parallel()

	w := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	handler := &deadlineAtLogHandler{w: w}
	h := &Hub{opt: &opt{writeTimeout: 0, dispatchTimeout: time.Second, logger: slog.New(handler)}}
	s := NewLocalSubscriber("", slog.Default(), &TopicMatcherStore{})
	rc := h.newResponseController(w, s)

	// Two chunks: the first one is logged mid-batch, the second once the batch is flushed.
	updates := make([]*Update, 4)
	for i := range updates {
		updates[i] = &Update{ID: strconv.Itoa(i), Data: strings.Repeat("x", maxChunkSize*2/5)}
	}

	for _, u := range updates[1:] {
		s.out <- u
	}

	require.True(t, h.writeUpdates(t.Context(), rc, s, updates[0], func() bool { return false }, true))
	require.Len(t, handler.deadlines, 4)

	for _, d := range handler.deadlines {
		assert.True(t, d.IsZero())
	}
}

// bodyAtLogHandler records the length of the body written when each record is logged.
type bodyAtLogHandler struct {
	slog.Handler

	w       *deadlineRecorder
	lengths []int
}

func (h *bodyAtLogHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *bodyAtLogHandler) Handle(context.Context, slog.Record) error {
	h.lengths = append(h.lengths, h.w.Body.Len())

	return nil
}

// Updates are logged once their chunk is written, so that debug logging retains at most a chunk of them.
func TestWriteUpdatesLogsEachChunk(t *testing.T) {
	t.Parallel()

	w := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	handler := &bodyAtLogHandler{w: w}
	h := &Hub{opt: &opt{writeTimeout: 0, dispatchTimeout: time.Second, logger: slog.New(handler)}}
	s := NewLocalSubscriber("", slog.Default(), &TopicMatcherStore{})
	rc := h.newResponseController(w, s)

	updates := make([]*Update, 4)
	for i := range updates {
		updates[i] = &Update{ID: strconv.Itoa(i), Data: strings.Repeat("x", maxChunkSize*2/5)}
	}

	for _, u := range updates[1:] {
		s.out <- u
	}

	require.True(t, h.writeUpdates(t.Context(), rc, s, updates[0], func() bool { return false }, true))

	first, all := len(updates[0].String())+len(updates[1].String()), w.Body.Len()
	assert.Equal(t, []int{first, first, all, all}, handler.lengths)
}

// sentLogHandler calls onSent for each "Update sent" record.
type sentLogHandler struct {
	slog.Handler

	onSent func()
}

func (h *sentLogHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *sentLogHandler) Handle(_ context.Context, r slog.Record) error {
	if r.Message == "Update sent" {
		h.onSent()
	}

	return nil
}

// An interruption arriving while written updates are logged is handled before the next update is dequeued.
func TestWriteUpdatesInterruptedWhileLogging(t *testing.T) {
	t.Parallel()

	var logged bool

	w := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	h := &Hub{opt: &opt{writeTimeout: 0, dispatchTimeout: time.Second, logger: slog.New(&sentLogHandler{onSent: func() { logged = true }})}}
	s := NewLocalSubscriber("", slog.Default(), &TopicMatcherStore{})
	rc := h.newResponseController(w, s)
	large := &Update{ID: "a", Data: strings.Repeat("x", maxChunkSize)}

	s.out <- &Update{ID: "b", Data: "b"}

	require.True(t, h.writeUpdates(t.Context(), rc, s, large, func() bool { return logged }, true))
	assert.Equal(t, large.String(), w.Body.String())
	assert.Len(t, s.out, 1)
	assert.Nil(t, rc.heldUpdate)
	// The flush gets its own dispatch deadline, the previous one having been cleared before logging.
	assertDeadlines(t, w.deadlines, true, false, true, false)
}

// A written chunk is logged before the next one is written, even if that write fails.
func TestWriteUpdatesLogsChunkBeforeFailedWrite(t *testing.T) {
	t.Parallel()

	var sent int

	w := &failingWriter{deadlineRecorder: &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}, ok: 1}
	h := &Hub{opt: &opt{writeTimeout: 0, dispatchTimeout: time.Second, logger: slog.New(&sentLogHandler{onSent: func() { sent++ }})}}
	s := NewLocalSubscriber("", slog.Default(), &TopicMatcherStore{})
	rc := h.newResponseController(w, s)

	s.out <- &Update{ID: "b", Data: strings.Repeat("x", maxChunkSize)}

	require.False(t, h.writeUpdates(t.Context(), rc, s, &Update{ID: "a", Data: "a"}, func() bool { return false }, true))
	assert.Equal(t, 1, sent)
}

// An update filling a chunk is written before the next one is read.
func TestWriteUpdatesWritesFullChunkAtOnce(t *testing.T) {
	t.Parallel()

	h := &Hub{opt: &opt{writeTimeout: 0, dispatchTimeout: time.Second}}
	w := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	s := NewLocalSubscriber("", slog.Default(), &TopicMatcherStore{})
	rc := h.newResponseController(w, s)
	large := &Update{ID: "a", Data: strings.Repeat("x", maxChunkSize)}

	s.out <- &Update{ID: "b", Data: "b"}

	var written int

	require.True(t, h.writeUpdates(t.Context(), rc, s, large, func() bool {
		written = w.Body.Len()

		return false
	}, false))
	assert.Equal(t, len(large.String()), written)
}

// An update dequeued once the batch is interrupted waits for the subscribe loop
// to handle the interruption before being written.
func TestWriteUpdatesHoldsUpdateWhenInterrupted(t *testing.T) {
	t.Parallel()

	h := &Hub{opt: &opt{writeTimeout: 0, dispatchTimeout: time.Second}}
	w := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	s := NewLocalSubscriber("", slog.Default(), &TopicMatcherStore{})
	rc := h.newResponseController(w, s)

	large := &Update{ID: "b", Data: strings.Repeat("x", maxChunkSize)}
	for _, u := range []*Update{large, {ID: "c", Data: "c"}} {
		s.out <- u
	}

	// The interruption arrives while the first chunk is written.
	interrupted := func() bool { return w.Body.Len() > 0 }

	require.True(t, h.writeUpdates(t.Context(), rc, s, &Update{ID: "a", Data: "a"}, interrupted, false))
	assert.Equal(t, "id: a\ndata: a\n\n", w.Body.String())
	assert.True(t, w.Flushed)
	assert.Same(t, large, rc.heldUpdate)
	assert.Len(t, s.out, 1)
}

// stepRecorder records, in order, the events written to a subscriber and the drains it handles.
type stepRecorder struct {
	*subscribeRecorder
	slog.Handler

	mu    sync.Mutex
	steps []string
	// onWrite is called with the ID of each written event.
	onWrite func(id string)
}

func (r *stepRecorder) Write(b []byte) (int, error) {
	for line := range strings.SplitSeq(string(b), "\n") {
		if id, ok := strings.CutPrefix(line, "id: "); ok {
			r.record("write " + id)
			r.onWrite(id)
		}
	}

	return r.subscribeRecorder.Write(b)
}

func (r *stepRecorder) Enabled(context.Context, slog.Level) bool { return true }

func (r *stepRecorder) Handle(_ context.Context, record slog.Record) error {
	if record.Message == "Hub is draining, rescheduling disconnection" {
		r.record("drain")
	}

	return nil
}

func (r *stepRecorder) WithAttrs([]slog.Attr) slog.Handler { return r }

func (r *stepRecorder) WithGroup(string) slog.Handler { return r }

func (r *stepRecorder) record(step string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.steps = append(r.steps, step)
}

// An update dequeued by a batch that a drain interrupts is written once the drain is handled, before newer updates.
func TestSubscribeWritesHeldUpdateAfterDrain(t *testing.T) {
	t.Parallel()

	// Time stands still while the handler works: the random drain offset cannot expire mid-test.
	synctest.Test(t, func(t *testing.T) {
		transport := createBoltTransport(t, 0, 0)

		for _, u := range []*Update{
			{ID: "a", Data: "a"},
			{ID: "b", Data: strings.Repeat("x", maxChunkSize)},
			{ID: "c", Data: "c"},
		} {
			u.Topics = []string{"https://example.com/a"}
			require.NoError(t, transport.Dispatch(t.Context(), u))
		}

		ctx, cancel := context.WithCancel(t.Context())
		w := &stepRecorder{subscribeRecorder: newSubscribeRecorder()}
		hub := hubDrainTestHub(t.Context(), t, time.Hour, time.Minute, WithTransport(transport), WithLogger(slog.New(w)))

		// The drain starts while the first update is written, the subscriber disconnects once the last one is.
		w.onWrite = func(id string) {
			switch id {
			case "a":
				hub.Drain()
			case "c":
				cancel()
			}
		}

		req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match=https://example.com/a&last_event_id="+EarliestLastEventID, nil).WithContext(ctx)
		hub.SubscribeHandler(w, req)

		assert.Equal(t, []string{"write a", "drain", "write b", "write c"}, w.steps)
	})
}

// Updates queued before a disconnection are still delivered.
func TestWriteUpdatesDeliversQueueOnDisconnection(t *testing.T) {
	t.Parallel()

	h := &Hub{opt: &opt{writeTimeout: 0, dispatchTimeout: time.Second}}
	w := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	s := NewLocalSubscriber("", slog.Default(), &TopicMatcherStore{})
	rc := h.newResponseController(w, s)

	for _, id := range []string{"b", "c"} {
		s.out <- &Update{ID: id, Data: id}
	}

	s.Disconnect()

	require.True(t, h.writeUpdates(t.Context(), rc, s, &Update{ID: "a", Data: "a"}, func() bool { return false }, false))
	assert.Equal(t, "id: a\ndata: a\n\nid: b\ndata: b\n\nid: c\ndata: c\n\n", w.Body.String())
}

// failingWriter fails every write after the first ok ones.
type failingWriter struct {
	*deadlineRecorder

	ok int
}

func (w *failingWriter) Write(b []byte) (int, error) {
	if w.ok == 0 {
		return 0, errWriteFailed
	}

	w.ok--

	return w.deadlineRecorder.Write(b)
}

var errWriteFailed = errors.New("write failed")

// A failed write ends the batch, and the subscriber is disconnected.
func TestWriteUpdatesFailedWrite(t *testing.T) {
	t.Parallel()

	// The first two updates share a chunk, the last two another one.
	for ok, written := range []int{0, 2} {
		h := &Hub{opt: &opt{writeTimeout: 0, dispatchTimeout: time.Second, logger: slog.Default()}}
		w := &failingWriter{deadlineRecorder: &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}, ok: ok}
		s := NewLocalSubscriber("", slog.Default(), &TopicMatcherStore{})
		rc := h.newResponseController(w, s)

		updates := make([]*Update, 4)
		for i := range updates {
			updates[i] = &Update{ID: strconv.Itoa(i), Data: strings.Repeat("x", maxChunkSize*2/5)}
		}

		for _, u := range updates[1:] {
			s.out <- u
		}

		require.False(t, h.writeUpdates(t.Context(), rc, s, updates[0], func() bool { return false }, true))

		var want strings.Builder
		for _, u := range updates[:written] {
			want.WriteString(u.String())
		}

		assert.Equal(t, want.String(), w.Body.String())
	}
}

// A batch must stop at the write deadline, which may be the token exp.
func TestWriteUpdatesRefusedPastWriteDeadline(t *testing.T) {
	t.Parallel()

	h := &Hub{opt: &opt{writeTimeout: 0, dispatchTimeout: time.Second}}
	w := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	s := NewLocalSubscriber("", slog.Default(), &TopicMatcherStore{})
	rc := h.newResponseController(w, s)
	rc.writeDeadline = time.Now().Add(-time.Millisecond)

	s.out <- &Update{ID: "b", Data: "b"}

	assert.False(t, h.writeUpdates(t.Context(), rc, s, &Update{ID: "a", Data: "a"}, func() bool { return false }, false))
	assert.Empty(t, w.Body.String())
}

// Near the write deadline, a dispatch deadline is capped at it rather than
// skipped, which would leave a previous update's shorter deadline armed.
func TestDispatchWriteDeadlineCappedAtWriteDeadline(t *testing.T) {
	t.Parallel()

	h := &Hub{opt: &opt{writeTimeout: 0, dispatchTimeout: time.Second}}
	w := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	rc := h.newResponseController(w, &LocalSubscriber{})
	rc.writeDeadline = time.Now().Add(100 * time.Millisecond)

	require.True(t, rc.setDispatchWriteDeadline(t.Context()))
	assert.Equal(t, []time.Time{rc.writeDeadline}, w.deadlines)
}

// An interrupted batch leaves the remaining updates queued for the next one.
func TestWriteUpdatesInterrupted(t *testing.T) {
	t.Parallel()

	h := &Hub{opt: &opt{writeTimeout: 0, dispatchTimeout: time.Second}}
	w := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	s := NewLocalSubscriber("", slog.Default(), &TopicMatcherStore{})
	rc := h.newResponseController(w, s)

	s.out <- &Update{ID: "b", Data: "b"}

	require.True(t, h.writeUpdates(t.Context(), rc, s, &Update{ID: "a", Data: "a"}, func() bool { return true }, false))
	assert.Equal(t, "id: a\ndata: a\n\n", w.Body.String())
	assert.Len(t, s.out, 1)
}

func TestResponseControllerInterrupted(t *testing.T) {
	t.Parallel()

	closed := make(chan struct{})
	close(closed)

	canceled, cancel := context.WithCancel(t.Context())
	cancel()

	rc := &responseController{}
	assert.False(t, rc.interrupted(t.Context().Done(), nil, nil))
	assert.True(t, rc.interrupted(canceled.Done(), nil, nil))
	assert.True(t, rc.interrupted(t.Context().Done(), closed, nil))
	assert.True(t, rc.interrupted(t.Context().Done(), nil, closed))

	rc.disconnectionTime = time.Now().Add(time.Hour)
	assert.False(t, rc.interrupted(t.Context().Done(), nil, nil))

	rc.disconnectionTime = time.Now().Add(-time.Millisecond)
	assert.True(t, rc.interrupted(t.Context().Done(), nil, nil))
}

// refusingTransport records dispatched updates and removed subscribers and
// refuses to register subscribers, to exercise the registration-failure path.
type refusingTransport struct {
	err        error
	dispatched []*Update
	removed    []*LocalSubscriber
}

func (t *refusingTransport) Dispatch(_ context.Context, u *Update) error {
	t.dispatched = append(t.dispatched, u)

	return nil
}

func (t *refusingTransport) AddSubscriber(context.Context, *LocalSubscriber) error {
	if t.err != nil {
		return t.err
	}

	return ErrClosedTransport
}

func (t *refusingTransport) RemoveSubscriber(_ context.Context, s *LocalSubscriber) error {
	t.removed = append(t.removed, s)

	return nil
}

func (t *refusingTransport) Close(context.Context) error { return nil }

// A registration that fails must not announce a subscription that never
// existed, nor take it back with a compensating active:false.
func TestNoSubscriptionEventWhenRegistrationFails(t *testing.T) {
	t.Parallel()

	transport := &refusingTransport{}
	hub := createAnonymousDummy(t, WithSubscriptions(), WithTransport(transport))

	req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match=https://example.com/foo", nil)
	w := httptest.NewRecorder()

	hub.SubscribeHandler(w, req)

	resp := w.Result()

	t.Cleanup(func() {
		require.NoError(t, resp.Body.Close())
	})

	assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
	assert.Empty(t, transport.dispatched)
}

// A transport refusing a subscriber on purpose gets the same answer as the hub's own limits.
func TestSubscribeRejectedByTransport(t *testing.T) {
	t.Parallel()

	transport := &refusingTransport{err: fmt.Errorf("license limit: %w", ErrSubscriptionRejected)}
	hub := createAnonymousDummy(t, WithTransport(transport))

	req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match=https://example.com/foo", nil)
	w := httptest.NewRecorder()

	hub.SubscribeHandler(w, req)

	resp := w.Result()

	t.Cleanup(func() {
		require.NoError(t, resp.Body.Close())
	})

	assert.Equal(t, http.StatusTooManyRequests, resp.StatusCode)
	assert.NotEmpty(t, resp.Header.Get("Retry-After"))
	assert.Len(t, transport.removed, 1)
}

// Each matcher becomes the topic of a subscription event matched against every
// connected subscriber, so their total length is bounded before registration.
func TestSubscriptionEventsTooLong(t *testing.T) {
	t.Parallel()

	query := url.Values{}
	for i := range maxMatcherCount {
		query.Add("match", strconv.Itoa(i)+strings.Repeat("<", maxPatternLength-3))
	}

	transport := &refusingTransport{}
	hub := createAnonymousDummy(t, WithSubscriptions(), WithTransport(transport))

	req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?"+query.Encode(), nil)
	w := httptest.NewRecorder()

	hub.SubscribeHandler(w, req)

	resp := w.Result()
	require.NoError(t, resp.Body.Close())

	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	assert.Empty(t, transport.dispatched)
}

// A transport may have listed the subscriber before failing, so it must be
// removed and disconnected rather than left behind.
func TestSubscriberRemovedWhenRegistrationFails(t *testing.T) {
	t.Parallel()

	transport := &refusingTransport{}
	hub := createAnonymousDummy(t, WithTransport(transport))

	req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match=https://example.com/foo", nil)
	w := httptest.NewRecorder()

	hub.SubscribeHandler(w, req)

	resp := w.Result()

	t.Cleanup(func() {
		require.NoError(t, resp.Body.Close())
	})

	assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
	require.Len(t, transport.removed, 1)
	assert.True(t, transport.removed[0].disconnected.Load())
}

// A HEAD response ends with its header, so a stream behind it would hold the
// connection and its permit until write_timeout.
func TestSubscribeHeadOpensNoStream(t *testing.T) {
	t.Parallel()

	transport := &refusingTransport{}
	hub := createAnonymousDummy(t, WithSubscriptions(), WithTransport(transport), WithSubscriptionLimits(SubscriptionLimits{Total: 1}))

	for range 2 {
		req := httptest.NewRequest(http.MethodHead, defaultHubURL+"?match=https://example.com/foo", nil)
		w := httptest.NewRecorder()

		hub.SubscribeHandler(w, req)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "text/event-stream", w.Header().Get("Content-Type"))
		assert.Zero(t, hub.subscriptionLimiter.total)
	}

	assert.Empty(t, transport.dispatched)
	assert.Empty(t, transport.removed)
}

// The subscription is announced once it exists, so a subscriber authorized for
// the subscriptions namespace sees its own arrival and needs no reconciliation
// against the snapshot it fetched from the subscription API.
func TestSubscriptionEventReachesTheSubscriberItDescribes(t *testing.T) {
	t.Parallel()

	hub := createDummy(t, WithSubscriptions())

	req := httptest.NewRequest(http.MethodGet,
		defaultHubURL+"?match_urlpattern=/.well-known/mercure/subscriptions/:mt/:m/:s", nil)
	req.AddCookie(&http.Cookie{
		Name:  defaultCookieName,
		Value: createDummyAuthorizedJWT(roleSubscriber, []string{"*"}),
	})

	w := newSubscribeRecorder()

	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()

	hub.SubscribeHandler(w, req.WithContext(ctx))

	body := w.Body.String()
	assert.Contains(t, body, "event: mercure")

	subs := sseSubscriptions(t, body)
	require.NotEmpty(t, subs)
	assert.True(t, slices.ContainsFunc(subs, func(sub subscription) bool {
		return sub.Active && sub.Match == "/.well-known/mercure/subscriptions/:mt/:m/:s"
	}), "the subscriber was not told about its own subscription")
}

// A QUERY naming no media type at all is incorrect by definition, so it is a
// bad request rather than an unsupported one (RFC 10008, Section 2.3).
func TestQuerySubscribeWithoutMediaTypeRejectedWith400(t *testing.T) {
	t.Parallel()

	hub := createAnonymousDummy(t)

	req := httptest.NewRequest(methodQuery, defaultHubURL,
		strings.NewReader("match=https://example.com/books/1"))

	w := httptest.NewRecorder()
	hub.SubscribeHandler(w, req)

	resp := w.Result()

	t.Cleanup(func() { assert.NoError(t, resp.Body.Close()) })

	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
}

// A QUERY naming a media type the hub cannot read as a subscription is
// unsupported: its content is not read as a form (RFC 10008, Section 2.3).
func TestQuerySubscribeUnsupportedMediaTypeRejectedWith415(t *testing.T) {
	t.Parallel()

	hub := createAnonymousDummy(t)

	req := httptest.NewRequest(methodQuery, defaultHubURL,
		strings.NewReader(`{"match": "https://example.com/books/1"}`))
	req.Header.Set("Content-Type", "application/json")

	w := httptest.NewRecorder()
	hub.SubscribeHandler(w, req)

	resp := w.Result()

	t.Cleanup(func() { assert.NoError(t, resp.Body.Close()) })

	assert.Equal(t, http.StatusUnsupportedMediaType, resp.StatusCode)
}

// Media type parameters do not change what the body is.
func TestQuerySubscribeMediaTypeParametersAccepted(t *testing.T) {
	t.Parallel()

	hub := createAnonymousDummy(t)

	ctx, cancel := context.WithCancel(t.Context())
	req := httptest.NewRequest(methodQuery, defaultHubURL,
		strings.NewReader("match=https://example.com/books/1")).WithContext(ctx)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=UTF-8")

	w := &responseTester{
		expectedStatusCode: http.StatusOK,
		expectedBody:       ":\n",
		tb:                 t,
		cancel:             cancel,
	}
	hub.SubscribeHandler(w, req)
}

// A subscription that named no media type it will read is not refusing any,
// and the most specific matching range decides. Only one refusing
// text/event-stream is answered 406, there being nothing left to send it.
func TestAcceptsEventStream(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		accept []string
		want   bool
	}{
		"absent":                 {nil, true},
		"empty":                  {[]string{""}, true},
		"exact":                  {[]string{"text/event-stream"}, true},
		"wildcard":               {[]string{"*/*"}, true},
		"type wildcard":          {[]string{"text/*"}, true},
		"weighted":               {[]string{"application/json;q=0.8, text/event-stream;q=0.2"}, true},
		"refused exact":          {[]string{"text/event-stream;q=0"}, false},
		"refused wildcard":       {[]string{"*/*;q=0"}, false},
		"specific grant wins":    {[]string{"*/*;q=0, text/event-stream"}, true},
		"specific refusal wins":  {[]string{"*/*, text/event-stream;q=0"}, false},
		"other types only":       {[]string{"application/json"}, false},
		"split over field lines": {[]string{"application/json;q=0.8", "text/event-stream;q=0.2"}, true},
		"split refusal":          {[]string{"application/json", "text/event-stream;q=0"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			req := httptest.NewRequest(http.MethodGet, defaultHubURL, nil)
			for _, a := range tc.accept {
				req.Header.Add("Accept", a)
			}

			assert.Equal(t, tc.want, acceptsEventStream(req))
		})
	}
}

// A subscription refusing the only media type the hub streams leaves nothing
// to send it, whether it asked with GET or QUERY.
func TestSubscribeRefusedResponseMediaTypeRejectedWith406(t *testing.T) {
	t.Parallel()

	hub := createAnonymousDummy(t)

	req := httptest.NewRequest(http.MethodGet,
		defaultHubURL+"?match=https://example.com/books/1", nil)
	req.Header.Set("Accept", "text/event-stream;q=0")

	w := httptest.NewRecorder()
	hub.SubscribeHandler(w, req)

	resp := w.Result()

	t.Cleanup(func() { assert.NoError(t, resp.Body.Close()) })

	assert.Equal(t, http.StatusNotAcceptable, resp.StatusCode)
}

func TestQuerySubscribeRefusedResponseMediaTypeRejectedWith406(t *testing.T) {
	t.Parallel()

	hub := createAnonymousDummy(t)

	req := httptest.NewRequest(methodQuery, defaultHubURL,
		strings.NewReader("match=https://example.com/books/1"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	w := httptest.NewRecorder()
	hub.SubscribeHandler(w, req)

	resp := w.Result()

	t.Cleanup(func() { assert.NoError(t, resp.Body.Close()) })

	assert.Equal(t, http.StatusNotAcceptable, resp.StatusCode)
}

// A subscription is answered with the media types a QUERY body can express it
// in, so a client learns what the hub reads (RFC 10008, Section 3) — on
// refusals included: a client told 415 needs to know what to send instead.
func TestSubscribeAcceptQuery(t *testing.T) {
	t.Parallel()

	hub := createAnonymousDummy(t)

	ctx, cancel := context.WithCancel(t.Context())
	req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match=https://example.com/foo", nil).WithContext(ctx)

	w := &responseTester{
		header:             http.Header{},
		expectedStatusCode: http.StatusOK,
		expectedBody:       ":\n",
		tb:                 t,
		cancel:             cancel,
	}
	hub.SubscribeHandler(w, req)

	assert.Equal(t, "application/x-www-form-urlencoded", w.Header().Get("Accept-Query"))
}

func TestSubscribeAcceptQueryOnUnsupportedMediaType(t *testing.T) {
	t.Parallel()

	hub := createAnonymousDummy(t)

	req := httptest.NewRequest(methodQuery, defaultHubURL, strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")

	w := httptest.NewRecorder()
	hub.SubscribeHandler(w, req)

	resp := w.Result()

	t.Cleanup(func() { assert.NoError(t, resp.Body.Close()) })

	assert.Equal(t, http.StatusUnsupportedMediaType, resp.StatusCode)
	assert.Equal(t, "application/x-www-form-urlencoded", resp.Header.Get("Accept-Query"))
}

// A subscription asks intermediaries to forward each chunk as it is produced
// rather than buffered (RFC 10036), which SSE needs as much as any
// incremental response.
func TestSubscribeIncremental(t *testing.T) {
	t.Parallel()

	hub := createAnonymousDummy(t)

	ctx, cancel := context.WithCancel(t.Context())
	req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match=https://example.com/foo", nil).WithContext(ctx)

	w := &responseTester{
		header:             http.Header{},
		expectedStatusCode: http.StatusOK,
		expectedBody:       ":\n",
		tb:                 t,
		cancel:             cancel,
	}
	hub.SubscribeHandler(w, req)

	assert.Equal(t, "?1", w.Header().Get("Incremental"))
}

func TestSubscribeSendsNoConnectionHeader(t *testing.T) {
	t.Parallel()

	hub := createAnonymousDummy(t)

	ctx, cancel := context.WithCancel(t.Context())
	req := httptest.NewRequest(http.MethodGet, defaultHubURL+"?match=https://example.com/foo", nil).WithContext(ctx)

	w := &responseTester{
		header:             http.Header{},
		expectedStatusCode: http.StatusOK,
		expectedBody:       ":\n",
		tb:                 t,
		cancel:             cancel,
	}
	hub.SubscribeHandler(w, req)

	assert.Empty(t, w.Header().Values("Connection"))

	head := httptest.NewRecorder()
	hub.SubscribeHandler(head, httptest.NewRequest(http.MethodHead, defaultHubURL+"?match=https://example.com/foo", nil))

	assert.Equal(t, http.StatusOK, head.Code)
	assert.Equal(t, "text/event-stream", head.Header().Get("Content-Type"))
	assert.Empty(t, head.Header().Values("Connection"))
}
