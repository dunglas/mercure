// Copyright (c) Kévin Dunglas <kevin@dunglas.dev>, https://mercure.rocks
// Licensed under AGPL-3.0-only with the Mercure Library Exception, see COPYRIGHT.

//go:build deprecated_topic && deprecated_claim

package mercure

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func stringsToDeprecatedClaims(patterns []string) []matcherClaim {
	matchers := stringsToDeprecatedMatchers(patterns)

	claims := make([]matcherClaim, len(matchers))
	for i, m := range matchers {
		claims[i] = matcherClaim{TopicMatcher: m}
	}

	return claims
}

// createDeprecatedDummy builds a Hub exactly like createDummy, plus
// WithProtocolVersionCompatibility(8) so the test runs through the v8
// compat code path (bare-string JWT claims, `topic=` query parameter,
// deprecated subscription routes).
func createDeprecatedDummy(tb testing.TB, options ...Option) *Hub {
	tb.Helper()

	return createDummy(tb, append([]Option{WithProtocolVersionCompatibility(8)}, options...)...)
}

// createDeprecatedAuthorizedJWT mirrors createDummyAuthorizedJWT but emits
// v8 bare-string claims so topic selectors with `{var}` placeholders fall
// back to the URI-template matcher on the hub side.
//
//nolint:unparam // kept symmetric with createDummyAuthorizedJWT; role may be either.
func createDeprecatedAuthorizedJWT(r role, topics []string, payload ...any) string {
	var p any = struct {
		Foo string `json:"foo"`
	}{Foo: "bar"}
	if len(payload) > 0 {
		p = payload[0]
	}

	token := jwt.New(jwt.SigningMethodHS256)

	var key []byte

	switch r {
	case rolePublisher:
		token.Claims = &claims{
			Mercure:          mercureClaim{Publish: stringsToDeprecatedClaims(topics)},
			RegisteredClaims: jwt.RegisteredClaims{},
		}
		key = []byte("publisher")

	case roleSubscriber:
		token.Claims = &claims{
			Mercure: mercureClaim{
				Subscribe: stringsToDeprecatedClaims(topics),
				Payload:   p,
			},
			RegisteredClaims: jwt.RegisteredClaims{},
		}

		key = []byte("subscriber")
	}

	tokenString, _ := token.SignedString(key)

	return tokenString
}

// URL Patterns read a topic after dot-segment removal: a template must not
// authorize or deliver it under the raw spelling.
func TestDeprecatedTemplateIgnoresDotSegments(t *testing.T) {
	t.Parallel()

	for _, c := range []struct{ template, topic, urlPattern string }{
		{"https://example.com/users/1/{+rest}", "https://example.com/users/1/../2/inbox", "https://example.com/users/2/*"},
		{"https://example.com/users/1/{id}", "https://example.com/users/1/..", "https://example.com/users/"},
		{"https:{id}/inbox", "https:../inbox", "/inbox"},
		{"https:{id}/inbox", "https:%2e%2E/inbox", "/inbox"},
	} {
		t.Run(c.topic, func(t *testing.T) {
			t.Parallel()

			for _, mode := range []int{7, 8} {
				hub := createDummy(t, WithProtocolVersionCompatibility(mode))
				require.True(t, hub.topicMatcherStore.matches([]string{c.topic}, TopicMatcher{Type: MatcherTypeURLPattern, Pattern: c.urlPattern}))

				form := url.Values{"topic": {c.topic}, "private": {"on"}}
				req := httptest.NewRequest(http.MethodPost, defaultHubURL, strings.NewReader(form.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", bearerPrefix+createDeprecatedAuthorizedJWT(rolePublisher, []string{c.template}))

				w := httptest.NewRecorder()
				hub.PublishHandler(w, req)
				assert.Equal(t, http.StatusForbidden, w.Code, "mode %d", mode)

				s := NewLocalSubscriber("", slog.Default(), hub.topicMatcherStore)
				s.setMatchers(stringsToDeprecatedMatchers([]string{c.template}), stringsToDeprecatedMatchers([]string{c.template}))
				assert.False(t, s.Match(&Update{Topics: []string{c.topic}, Private: true}), "mode %d", mode)
			}
		})
	}
}
