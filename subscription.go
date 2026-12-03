// Copyright (c) Kévin Dunglas <kevin@dunglas.dev>, https://mercure.rocks
// Licensed under AGPL-3.0-only with the Mercure Library Exception, see COPYRIGHT.

package mercure

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"go.opentelemetry.io/otel/trace"
)

const (
	subscriptionsPath = "/subscriptions"
	subscriptionsURL  = defaultHubURL + subscriptionsPath

	subscriptionMatchURL     = defaultHubURL + subscriptionsPath + "/{match_type}/{match}/{subscriber}"
	subscriptionsForMatchURL = defaultHubURL + subscriptionsPath + "/{match_type}/{match}"

	paramSubscriber = "subscriber"

	// reservedEventType is the SSE "event" field value the hub sets on every
	// update it generates itself (currently subscription events). Publishers
	// are forbidden from using it (see Update.Validate) so that a client
	// listening for it over a shared connection cannot receive forged events.
	reservedEventType = "mercure"
)

var (
	subscriptionContentType  = []string{"application/json"}         // nolint:gochecknoglobals
	subscriptionCacheControl = []string{"private, must-revalidate"} // nolint:gochecknoglobals
)

// etagValue encodes lastEventID as the content of an RFC 9110 §8.8.3
// entity-tag. Publish-time validation forbids control characters but still
// permits SP, DQUOTE and other non-etagc bytes, so those are percent-encoded to
// keep the header syntactically valid (a raw DQUOTE would break the wrapper).
// "%" is its own escape marker, so it is encoded too, keeping the mapping
// injective.
func etagValue(lastEventID string) string {
	var b strings.Builder

	for i := range len(lastEventID) {
		if c := lastEventID[i]; c < 0x21 || c == '"' || c == '%' || c == 0x7f {
			const hex = "0123456789ABCDEF"

			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&0x0f])
		} else {
			b.WriteByte(lastEventID[i])
		}
	}

	return b.String()
}

// linkQuote escapes a value for an RFC 8288 Link header quoted-string. Only
// DQUOTE and backslash need escaping; publish-time validation already forbids
// control characters in event identifiers (see etagValue).
func linkQuote(v string) string {
	if !strings.ContainsAny(v, `"\`) {
		return v
	}

	var b strings.Builder

	for i := range len(v) {
		if c := v[i]; c == '"' || c == '\\' {
			b.WriteByte('\\')
		}

		b.WriteByte(v[i])
	}

	return b.String()
}

type subscription struct {
	ID         string `json:"id"`
	Type       string `json:"type"`
	Subscriber string `json:"subscriber"`
	Topic      string `json:"topic,omitzero"`
	Match      string `json:"match,omitzero"`
	MatchType  string `json:"match_type,omitzero"`
	Active     bool   `json:"active"`
	// omitzero, not omitempty: under encoding/json/v2 "omitempty" drops a
	// payload that encodes as an empty object, which would silently discard a
	// token's `"payload": {}`. omitzero keeps it and drops only a nil payload.
	Payload any `json:"payload,omitzero"`
}

// subscriptionJSONOptions marshals subscription documents compactly: JSON
// whitespace is insignificant, and every newline in an indented document costs
// a further "data: " prefix once the SSE framing wraps it.
//
// The encoder keeps encoding/json/v2's defaults otherwise. In particular it
// does not escape <, > and & the way encoding/json v1 did: the hub serves these
// documents as application/json and text/event-stream with nosniff, never
// inside HTML, and escaping them here would only hide, from clients written
// against this hub, a mistake every other conforming hub would expose.
//
// Deterministic is the one non-default: it sorts map keys so a payload carried
// by a token serialises identically on every dispatch, which keeps events
// diffable. It is unmeasurably cheap.
//
//nolint:gochecknoglobals
var subscriptionJSONOptions = jsonv2.Deterministic(true)

type subscriptionCollection struct {
	ID            string         `json:"id"`
	Type          string         `json:"type"`
	Subscriptions []subscription `json:"subscriptions"`
}

// subscriptionFilter describes the filter to apply on a subscription listing,
// based on the URL path variables of the subscription API request.
//
// Either topic is set (deprecated URL /subscriptions/{topic}[/{subscriber}])
// or match_type+match are set (URL /subscriptions/{match_type}/{match}[/{subscriber}]).
type subscriptionFilter struct {
	topic     string
	matchType string
	match     string
}

// filterFromRequest builds a subscriptionFilter from the request's path values.
func filterFromRequest(r *http.Request) (subscriptionFilter, error) {
	f := subscriptionFilter{
		topic:     r.PathValue(paramTopic),
		matchType: r.PathValue(paramMatchType),
		match:     r.PathValue(paramMatch),
	}

	// Reject unknown matcher types with a 400 instead of silently serving an
	// empty listing. match_type is empty on the deprecated /{topic} routes.
	if f.matchType != "" && !knownMatcherType(MatcherType(f.matchType)) {
		return subscriptionFilter{}, ErrUnsupportedMatcherType
	}

	return f, nil
}

func (h *Hub) SubscriptionsHandler(w http.ResponseWriter, r *http.Request) {
	// Validate the URL shape before authorizing or fetching subscribers, so a
	// malformed request answers 400 without any response headers being set.
	filter, err := filterFromRequest(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)

		return
	}

	span, currentURL, subscribers, ok := h.initSubscription(w, r)
	defer span.End()

	if !ok {
		return
	}

	h.writeSubscriptionDocument(w, r, struct {
		ID            string           `json:"id"`
		Type          string           `json:"type"`
		Subscriptions subscriptionList `json:"subscriptions"`
	}{currentURL, "subscriptions", subscriptionList{subscribers, filter}})
}

// writeSubscriptionDocument streams v: a client that stops reading holds no
// copy of the document, and the write deadline releases the snapshot it lists.
func (h *Hub) writeSubscriptionDocument(w http.ResponseWriter, r *http.Request, v any) {
	dw := &deadlineWriter{w: w, rc: http.NewResponseController(w), dispatchTimeout: h.dispatchTimeout}
	if h.writeTimeout != 0 {
		dw.end = time.Now().Add(h.writeTimeout)
	}

	w.WriteHeader(http.StatusOK)

	if err := jsonv2.MarshalWrite(dw, v, subscriptionJSONOptions); err != nil {
		ctx := r.Context()

		if h.logger.Enabled(ctx, slog.LevelInfo) {
			h.logger.LogAttrs(ctx, slog.LevelInfo, "Failed to write subscription API response", slog.Any("error", err))
		}
	}
}

// deadlineWriter drops a client that stops reading for dispatchTimeout, or still reads after end.
type deadlineWriter struct {
	w               http.ResponseWriter
	rc              *http.ResponseController
	dispatchTimeout time.Duration
	end             time.Time
}

func (d *deadlineWriter) Write(p []byte) (int, error) {
	deadline := d.end
	if d.dispatchTimeout != 0 {
		if dt := time.Now().Add(d.dispatchTimeout); deadline.IsZero() || dt.Before(deadline) {
			deadline = dt
		}
	}

	if !deadline.IsZero() {
		if err := d.rc.SetWriteDeadline(deadline); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return 0, err //nolint:wrapcheck
		}
	}

	return d.w.Write(p) //nolint:wrapcheck
}

// subscriptionList encodes the subscriptions of a collection one at a time:
// a client that never reads the response must not hold a copy of it.
type subscriptionList struct {
	subscribers []*Subscriber
	filter      subscriptionFilter
}

func (l subscriptionList) MarshalJSONTo(enc *jsontext.Encoder) error {
	if err := enc.WriteToken(jsontext.BeginArray); err != nil {
		return err //nolint:wrapcheck
	}

	for _, subscriber := range l.subscribers {
		for s := range subscriber.subscriptions(l.filter, true) {
			if err := jsonv2.MarshalEncode(enc, s); err != nil {
				return err //nolint:wrapcheck
			}
		}
	}

	return enc.WriteToken(jsontext.EndArray) //nolint:wrapcheck
}

func (h *Hub) SubscriptionHandler(w http.ResponseWriter, r *http.Request) {
	// Validate the URL shape before authorizing or fetching subscribers, so a
	// malformed request answers 400 without any response headers being set.
	filter, err := filterFromRequest(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)

		return
	}

	id := r.PathValue(paramSubscriber)

	span, _, subscribers, ok := h.initSubscription(w, r)
	defer span.End()

	if !ok {
		return
	}

	sub, found := findSubscription(subscribers, id, filter)
	if !found {
		http.NotFound(w, r)

		return
	}

	h.writeSubscriptionDocument(w, r, sub)
}

func findSubscription(subscribers []*Subscriber, id string, filter subscriptionFilter) (subscription, bool) {
	for _, subscriber := range subscribers {
		if subscriber.ID != id {
			continue
		}

		for subscription := range subscriber.subscriptions(filter, true) {
			return subscription, true
		}
	}

	return subscription{}, false
}

// authorizeSubscriptionRequest checks the subscriber token against the
// subscription API URL, writing the HTTP error response on failure.
func (h *Hub) authorizeSubscriptionRequest(span trace.Span, w http.ResponseWriter, r *http.Request) bool {
	if !h.subscriberConfigured {
		h.writeAuthError(w, r, nil)

		return false
	}

	claims, err := h.authorize(r, false)
	if err != nil || claims == nil {
		h.writeAuthError(w, r, err)

		if err != nil {
			recordSpanError(span, err)
		}

		return false
	}

	// Authorize against the request path only, not the full request URI: the
	// subscription resource is identified by its path, so query parameters
	// (e.g. last_event_id) must not change whether a subscribe grant matches.
	if !claims.authz.grants(h.topicMatcherStore, actionSubscribe, r.URL.EscapedPath()) {
		h.writeBearerError(w, r, bearerErrInsufficientScope, http.StatusForbidden)

		return false
	}

	return true
}

func (h *Hub) initSubscription(w http.ResponseWriter, r *http.Request) (span trace.Span, currentURL string, subscribers []*Subscriber, ok bool) {
	ctx, span := startSpan(r.Context(), "mercure.subscriptions", trace.WithSpanKind(trace.SpanKindInternal))
	// The topic to authorize (and the collection id) is the absolute path in
	// relative form; RequestURI() would append the query string (e.g.
	// last_event_id), so the URL would no longer match an Exact matcher
	// byte-for-byte.
	currentURL = r.URL.EscapedPath()

	if !h.authorizeSubscriptionRequest(span, w, r) {
		return span, "", nil, false
	}

	transport, isSubTransport := h.transport.(TransportSubscribers)
	if !isSubTransport {
		panic("The transport isn't an instance of hub.TransportSubscribers")
	}

	lastEventID, subscribers, err := transport.GetSubscribers(ctx)
	if err != nil {
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)

		if h.logger.Enabled(ctx, slog.LevelError) {
			h.logger.LogAttrs(ctx, slog.LevelError, "Error retrieving subscribers", slog.Any("error", err))
		}

		recordSpanError(span, err)

		return span, currentURL, subscribers, false
	}

	// ETags are entity-tags (RFC 9110 §8.8.3): DQUOTE-wrapped etagc bytes.
	// etagValue percent-encodes anything outside etagc (SP, DQUOTE, ...) that
	// publish-time validation still permits, so the header stays valid.
	etag := `"` + etagValue(lastEventID) + `"`
	// A 304 must carry the same ETag and cache directives as a 200.
	header := w.Header()
	header["ETag"] = []string{etag}
	// Cookie-authenticated listings need explicit protection from shared caches.
	header["Cache-Control"] = subscriptionCacheControl
	// Preserve the CORS middleware's Vary: Origin.
	header.Add("Vary", "Authorization")
	header.Add("Vary", "Cookie")

	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)

		return span, "", nil, false
	}

	header["Content-Type"] = subscriptionContentType
	// The reconciliation cursor is carried as the last-event-id attribute of the
	// rel="mercure" Link header, mirroring discovery, rather than a JSON body
	// property. Subscribers pass it back as the last_event_id query parameter.
	// Subscription events are a homogeneous stream (reserved "mercure" type, JSON
	// body), so the type and content-type attributes are advertised too.
	header["Link"] = []string{hubLink +
		`; last-event-id="` + linkQuote(lastEventID) +
		`"; type="` + reservedEventType +
		`"; content-type="` + subscriptionContentType[0] + `"`}

	return span, currentURL, subscribers, true
}
