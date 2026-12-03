// Copyright (c) Kévin Dunglas <kevin@dunglas.dev>, https://mercure.rocks
// Licensed under AGPL-3.0-only with the Mercure Library Exception, see COPYRIGHT.

//go:build deprecated_topic && deprecated_claim

package mercure

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSubscriptionsHandlerForTopic exercises the deprecated
// /subscriptions/{topic} route (only registered under
// WithProtocolVersionCompatibility(8)).
func TestSubscriptionsHandlerForTopic(t *testing.T) {
	t.Parallel()

	hub := createDeprecatedDummy(t)
	tms := &TopicMatcherStore{}
	ctx := t.Context()
	logger := slog.Default()

	s1 := NewLocalSubscriber("", logger, tms)
	s1.setMatchers(stringsToDeprecatedMatchers([]string{"https://example.com/foo"}), nil)
	require.NoError(t, hub.transport.AddSubscriber(ctx, s1))

	s2 := NewLocalSubscriber("", logger, tms)
	s2.setMatchers(stringsToDeprecatedMatchers([]string{"https://example.com/bar"}), nil)
	require.NoError(t, hub.transport.AddSubscriber(ctx, s2))

	router := http.NewServeMux()
	router.HandleFunc("GET "+subscriptionsForTopicURL, hub.SubscriptionsHandler)

	s2EscapedTopic := url.QueryEscape(s2.SubscribedMatchers[0].Pattern)

	req := httptest.NewRequest(http.MethodGet, defaultHubURL+subscriptionsPath+"/"+s2EscapedTopic, nil)
	req.AddCookie(&http.Cookie{Name: defaultCookieName, Value: createDeprecatedAuthorizedJWT(roleSubscriber, []string{"/.well-known/mercure/subscriptions/" + s2EscapedTopic})})

	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	res := w.Result()
	assert.Equal(t, http.StatusOK, res.StatusCode)
	require.NoError(t, res.Body.Close())

	var subscriptions subscriptionCollection
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &subscriptions))

	assert.Equal(t, defaultHubURL+subscriptionsPath+"/"+s2EscapedTopic, subscriptions.ID)
	assert.Equal(t, "subscriptions", subscriptions.Type)

	lastEventID, subscribers, _ := hub.transport.(TransportSubscribers).GetSubscribers(t.Context())

	assert.Equal(t, hubLink+`; last-event-id="`+lastEventID+`"; type="mercure"; content-type="application/json"`, res.Header.Get("Link"))
	require.NotEmpty(t, subscribers)

	for _, s := range subscribers {
		for _, sub := range s.getSubscriptions(subscriptionFilter{topic: "https://example.com/bar"}, true) {
			require.NotContains(t, "foo", sub.Topic)
			assert.Contains(t, subscriptions.Subscriptions, sub)
		}
	}
}

// TestSubscriptionHandlerForTopic exercises the deprecated
// /subscriptions/{topic}/{subscriber} route.
func TestSubscriptionHandlerForTopic(t *testing.T) {
	t.Parallel()

	hub := createDeprecatedDummy(t)
	tms := &TopicMatcherStore{}
	ctx := t.Context()
	logger := slog.Default()

	otherS := NewLocalSubscriber("", logger, tms)
	otherS.setMatchers(stringsToDeprecatedMatchers([]string{"https://example.com/other"}), nil)
	require.NoError(t, hub.transport.AddSubscriber(ctx, otherS))

	sTopics := []string{"https://example.com/other", "https://example.com/{foo}"}
	s := NewLocalSubscriber("", logger, tms)
	s.setMatchers(stringsToDeprecatedMatchers(sTopics), nil)
	require.NoError(t, hub.transport.AddSubscriber(ctx, s))

	router := http.NewServeMux()
	router.HandleFunc("GET "+subscriptionsForMatchURL, hub.subscriptionsForMatchOrTopicHandler)

	sEscapedTemplate := url.QueryEscape(s.SubscribedMatchers[1].Pattern)

	req := httptest.NewRequest(http.MethodGet, defaultHubURL+subscriptionsPath+"/"+sEscapedTemplate+"/"+s.EscapedID, nil)
	req.AddCookie(&http.Cookie{Name: defaultCookieName, Value: createDeprecatedAuthorizedJWT(roleSubscriber, []string{"/.well-known/mercure/subscriptions{/topic}{/subscriber}"})})

	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	res := w.Result()
	assert.Equal(t, http.StatusOK, res.StatusCode)
	require.NoError(t, res.Body.Close())

	var subscription subscription
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &subscription))

	expectedSub := s.getSubscriptions(subscriptionFilter{topic: sTopics[1]}, true)[0]
	assert.Equal(t, expectedSub, subscription)

	lastEventID, _, _ := hub.transport.(TransportSubscribers).GetSubscribers(t.Context())
	assert.Equal(t, hubLink+`; last-event-id="`+lastEventID+`"; type="mercure"; content-type="application/json"`, res.Header.Get("Link"))

	req = httptest.NewRequest(http.MethodGet, defaultHubURL+subscriptionsPath+"/notexist/"+s.EscapedID, nil)
	req.AddCookie(&http.Cookie{Name: defaultCookieName, Value: createDeprecatedAuthorizedJWT(roleSubscriber, []string{"/.well-known/mercure/subscriptions{/topic}{/subscriber}"})})

	w = httptest.NewRecorder()
	router.ServeHTTP(w, req)
	res = w.Result()
	assert.Equal(t, http.StatusNotFound, res.StatusCode)
	require.NoError(t, res.Body.Close())
}

// TestSubscriptionsForMatchOrTopicHandlerModernRoute checks that compatibility
// mode still serves /{match_type}/{match} as a collection.
func TestSubscriptionsForMatchOrTopicHandlerModernRoute(t *testing.T) {
	t.Parallel()

	hub := createDeprecatedDummy(t)

	sub := NewLocalSubscriber("", slog.Default(), hub.topicMatcherStore)
	matchers, err := hub.parseMatchers(url.Values{paramMatch: {"https://example.com/foo"}}, false)
	require.NoError(t, err)
	sub.setMatchers(matchers, nil)
	require.NoError(t, hub.transport.AddSubscriber(t.Context(), sub))

	router := http.NewServeMux()
	router.HandleFunc("GET "+subscriptionsForMatchURL, hub.subscriptionsForMatchOrTopicHandler)

	collURL := subscriptionsURL + "/" + sub.EscapedMatchers[0]

	req := httptest.NewRequest(http.MethodGet, collURL, nil)
	req.AddCookie(&http.Cookie{Name: defaultCookieName, Value: createDummyAuthorizedJWT(roleSubscriber, []string{collURL})})

	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var got subscriptionCollection
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
	assert.Equal(t, "subscriptions", got.Type)
	require.Len(t, got.Subscriptions, 1)
	assert.Equal(t, "https://example.com/foo", got.Subscriptions[0].Match)
}

// TestSubscriptionAPIRoutesInCompatibilityMode checks that the hub registers
// the modern and v8 subscription routes together without a pattern conflict.
func TestSubscriptionAPIRoutesInCompatibilityMode(t *testing.T) {
	t.Parallel()

	hub := createDeprecatedDummy(t, WithSubscriptions())

	sub := NewLocalSubscriber("", slog.Default(), hub.topicMatcherStore)
	sub.setMatchers(stringsToDeprecatedMatchers([]string{"https://example.com/foo"}), nil)
	require.NoError(t, hub.transport.AddSubscriber(t.Context(), sub))

	for _, path := range []string{
		subscriptionsURL + "/" + sub.EscapedMatchers[0],
		subscriptionsURL + "/" + sub.EscapedMatchers[0] + "/" + sub.EscapedID,
		subscriptionsURL + "/" + url.QueryEscape("https://example.com/foo"),
		subscriptionsURL + "/" + url.QueryEscape("https://example.com/foo") + "/" + sub.EscapedID,
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.AddCookie(&http.Cookie{Name: defaultCookieName, Value: createDeprecatedAuthorizedJWT(roleSubscriber, []string{"/.well-known/mercure/subscriptions{/topic}{/subscriber}", path})})

		w := httptest.NewRecorder()
		hub.ServeHTTP(w, req)
		assert.Equal(t, http.StatusOK, w.Code, path)
	}
}
