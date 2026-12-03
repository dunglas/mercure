// Copyright (c) Kévin Dunglas <kevin@dunglas.dev>, https://mercure.rocks
// Licensed under AGPL-3.0-only with the Mercure Library Exception, see COPYRIGHT.

package mercure

import (
	"context"
	"net/http"
	"net/url"

	"golang.org/x/net/http/httpguts"
)

// requestOriginKey keys the per-request origin resolved by an embedding server.
type requestOriginKey struct{}

// RequestOrigin is the scheme and host an embedding server resolved for the
// current request. The hub derives its per-request OAuth resource identifier
// and RFC 9728 protected resource metadata URL from it (see requestIdentity).
type RequestOrigin struct {
	Scheme string
	Host   string
}

// NewRequestOriginContext returns a copy of ctx carrying the resolved request
// origin. An embedding server (for example the Caddy module) calls it once per
// request before invoking the hub, passing scheme and host taken from a trusted
// source; the hub validates them against the public-URL allowlist. The Caddy
// module reads them from Caddy's request placeholders, which report the
// request's own Host and TLS state, overridden by the X-Forwarded-Proto and
// X-Forwarded-Host headers of requests from trusted_proxies only.
func NewRequestOriginContext(ctx context.Context, scheme, host string) context.Context {
	return context.WithValue(ctx, requestOriginKey{}, RequestOrigin{Scheme: scheme, Host: host})
}

// requestOrigin returns the origin an embedding server resolved for r, falling
// back to the request's own scheme and Host for standalone net/http use. The
// host is empty, which every caller refuses, unless it is an ASCII URL
// authority: the audience is derived from it, whatever the server validated.
func (h *Hub) requestOrigin(r *http.Request) (scheme, host string) {
	if o, ok := r.Context().Value(requestOriginKey{}).(RequestOrigin); ok {
		scheme, host = o.Scheme, o.Host
	} else {
		scheme, host = "http", r.Host
		if r.TLS != nil {
			scheme = schemeHTTPS
		}
	}

	if !httpguts.ValidHostHeader(host) {
		return scheme, ""
	}

	if u, err := url.Parse("//" + host); err != nil || u.Host != host {
		return scheme, ""
	}

	return scheme, host
}
