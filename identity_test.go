// Copyright (c) Kévin Dunglas <kevin@dunglas.dev>, https://mercure.rocks
// Licensed under AGPL-3.0-only with the Mercure Library Exception, see COPYRIGHT.

package mercure

import (
	"bufio"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// With no static resource identifier, the expected audience is derived from the
// public URL the client contacted, so a token minted for one host authorizes
// there and is rejected on another.
func TestAuthorizeDerivesAudienceFromRequestHost(t *testing.T) {
	t.Parallel()

	tms, err := NewTopicMatcherStore(0)
	require.NoError(t, err)

	hub, err := NewHub(t.Context(), testIssuerOption(), WithTopicMatcherStore(tms))
	require.NoError(t, err)

	details := []authorizationDetail{{
		Type:    authorizationDetailTypeMercure,
		Actions: []mercureAction{actionSubscribe},
		Topics:  stringsToDetailTopics([]string{"https://example.com/books/1"}),
	}}
	token := mintAccessToken([]byte("subscriber"), "https://a.example.com/.well-known/mercure", details)

	// Accepted on the host the token's aud names.
	r := httptest.NewRequest(http.MethodGet, "https://a.example.com"+defaultHubURL, nil)
	r.Header.Set("Authorization", bearerPrefix+token)
	c, err := hub.authorize(r, false)
	require.NoError(t, err)
	assert.NotNil(t, c)

	// Rejected on a different host: the derived audience no longer matches.
	r = httptest.NewRequest(http.MethodGet, "https://b.example.com"+defaultHubURL, nil)
	r.Header.Set("Authorization", bearerPrefix+token)
	_, err = hub.authorize(r, false)
	require.ErrorIs(t, err, ErrInvalidJWT)
}

// A request whose origin is not in the public-URL allowlist is rejected with
// 421 before any identity is derived from it; an allowed origin passes the
// guard. The scheme is pinned: an https allowlist rejects an http request.
func TestServeHTTPRejectsOriginNotInAllowlist(t *testing.T) {
	t.Parallel()

	hub := createDummy(t, WithPublicURLs([]string{"https://allowed.example.com"}))

	for _, target := range []string{
		"https://denied.example.com" + defaultHubURL,
		"http://allowed.example.com" + defaultHubURL, // right host, wrong scheme
	} {
		r := httptest.NewRequest(http.MethodGet, target, nil)
		w := httptest.NewRecorder()
		hub.ServeHTTP(w, r)
		assert.Equal(t, http.StatusMisdirectedRequest, w.Result().StatusCode, target)
	}

	r := httptest.NewRequest(http.MethodGet, "https://allowed.example.com"+defaultHubURL, nil)
	w := httptest.NewRecorder()
	hub.ServeHTTP(w, r)
	assert.NotEqual(t, http.StatusMisdirectedRequest, w.Result().StatusCode)
}

// With no Host there is no identity: modern mode must refuse every token rather
// than drop the audience check, and must not serve metadata with no "resource".
func TestNoRequestIdentityFailsClosed(t *testing.T) {
	t.Parallel()

	tms, err := NewTopicMatcherStore(0)
	require.NoError(t, err)

	hub, err := NewHub(t.Context(), testIssuerOption(), WithTopicMatcherStore(tms))
	require.NoError(t, err)
	require.Empty(t, hub.resourceIdentifier)

	token := mintAccessToken([]byte("subscriber"), "https://other.example.com/.well-known/mercure", nil)

	r, err := http.NewRequest(http.MethodGet, defaultHubURL, nil) //nolint:noctx
	require.NoError(t, err)
	require.Empty(t, r.Host)

	r.Header.Set("Authorization", bearerPrefix+token)

	_, err = hub.authorize(r, false)
	require.ErrorIs(t, err, ErrInvalidJWT)

	w := httptest.NewRecorder()
	hub.ProtectedResourceMetadataHandler(w, r)
	assert.Equal(t, http.StatusBadRequest, w.Result().StatusCode)

	// The request is refused outright rather than served without an identity.
	w = httptest.NewRecorder()
	hub.ServeHTTP(w, r)
	assert.Equal(t, http.StatusBadRequest, w.Result().StatusCode)
}

// A host that is not exactly an ASCII URL authority must not yield an
// identity, or a "/" would move the derived audience to another host and a
// non-ASCII letter would pass the case-insensitive public_urls comparison.
func TestMalformedHostYieldsNoIdentity(t *testing.T) {
	t.Parallel()

	tms, err := NewTopicMatcherStore(0)
	require.NoError(t, err)

	hub, err := NewHub(t.Context(), testIssuerOption(), WithTopicMatcherStore(tms))
	require.NoError(t, err)

	for _, host := range []string{
		"3232235777/x.hubs.example.com",
		"localhost?x.hubs.example.com",
		"localhost#x.hubs.example.com",
		`localhost\x.hubs.example.com`,
		"hub.example.com:/x",
		"[2001:db8::bad]/x.hubs.example.com",
		"hub.mysİte.example",
		"hub.myſite.example",
		"hub.example.com:bad",
		"hub.my%C5%BFite.example",
	} {
		token := mintAccessToken([]byte("subscriber"), "https://"+host+defaultHubURL, nil)

		r := httptest.NewRequest(http.MethodGet, "https://hub.example.com"+defaultHubURL, nil)
		r.Host = host
		r.Header.Set("Authorization", bearerPrefix+token)

		embedded := r.WithContext(NewRequestOriginContext(r.Context(), schemeHTTPS, host))
		for _, req := range []*http.Request{r, embedded} {
			identifier, metadataURL := hub.requestIdentity(req)
			assert.Empty(t, identifier, host)
			assert.Empty(t, metadataURL, host)

			_, err = hub.authorize(req, false)
			require.ErrorIs(t, err, ErrInvalidJWT, host)

			w := httptest.NewRecorder()
			hub.ServeHTTP(w, req)
			assert.Equal(t, http.StatusBadRequest, w.Result().StatusCode, host)
		}
	}

	for _, host := range []string{"hub.example.com", "hub.example.com:8443", "[2001:db8::1]:8443"} {
		r := httptest.NewRequest(http.MethodGet, "https://hub.example.com"+defaultHubURL, nil)
		r.Host = host
		identifier, _ := hub.requestIdentity(r)
		assert.Equal(t, "https://"+host+defaultHubURL, identifier)
	}
}

// A non-ASCII look-alike of a listed origin is refused, not let through by the
// case folding of the allowlist comparison.
func TestPublicURLsRejectNonASCIIHost(t *testing.T) {
	t.Parallel()

	hub := createDummy(t, WithPublicURLs([]string{"https://hub.mysite.example"}))

	r := httptest.NewRequest(http.MethodGet, "https://hub.mysite.example"+defaultHubURL, nil)
	r.Host = "hub.mysİte.example"
	w := httptest.NewRecorder()
	hub.ServeHTTP(w, r)
	assert.Equal(t, http.StatusBadRequest, w.Result().StatusCode)

	// An HTTP/1.1 absolute-form target sets r.Host from the decoded URL, past
	// the validation of the Host header.
	req, err := http.ReadRequest(bufio.NewReader(strings.NewReader(
		"GET https://hub.mys%C4%B0te.example" + defaultHubURL + " HTTP/1.1\r\nHost: hub.mysite.example\r\n\r\n")))
	require.NoError(t, err)
	require.Equal(t, "hub.mysİte.example", req.Host)

	req.TLS = &tls.ConnectionState{}
	w = httptest.NewRecorder()
	hub.ServeHTTP(w, req)
	assert.Equal(t, http.StatusBadRequest, w.Result().StatusCode)
}

// An anonymous hub derives an identity too, for the metadata URL it advertises,
// so a hostless request is refused there as well.
func TestNoRequestIdentityRefusedWhenAnonymous(t *testing.T) {
	t.Parallel()

	hub := createAnonymousDummy(t)

	r, err := http.NewRequest(http.MethodGet, defaultHubURL, nil) //nolint:noctx
	require.NoError(t, err)
	require.Empty(t, r.Host)

	w := httptest.NewRecorder()
	hub.ServeHTTP(w, r)
	assert.Equal(t, http.StatusBadRequest, w.Result().StatusCode)
}
