// Copyright (c) Kévin Dunglas <kevin@dunglas.dev>, https://mercure.rocks
// Licensed under AGPL-3.0-only with the Mercure Library Exception, see COPYRIGHT.

package mercure

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/golang-jwt/jwt/v5"
	wurl "github.com/nationallibraryofnorway/whatwg-url/url"
	"go.opentelemetry.io/otel/trace"
)

type updateContextKeyType struct{}

var UpdateContextKey updateContextKeyType //nolint:gochecknoglobals

// The reserved-namespace test itself lives in reservedtopic.go.

// Element-count caps prevent DoS amplification when callers fit many
// topics/matchers inside a request whose byte size is within transport
// limits (Caddy request_body, Go MaxHeaderBytes).
const (
	maxClaimMatchers = 1000 // mercure.subscribe / mercure.publish array
	maxPublishTopics = 1000 // "topic" form fields on publish
	// Persisted IDs are echoed in response headers.
	maxEventIDLength = 1024
	// Match cache keys retain the full topic text.
	maxTopicLength = maxPatternLength
	// Subscribe-side matcher count is capped by maxMatcherCount
	// (subscribematchers.go).
)

// Sentinel errors returned by Publish. Callers can branch on them via
// errors.Is.
var (
	ErrReservedTopic     = errors.New(`topic value resolves into the reserved "/.well-known/mercure" namespace`)
	ErrReservedWildcard  = errors.New(`topic value "*" is reserved for the wildcard matcher and cannot be published`)
	ErrInvalidEventID    = errors.New(`"id" field is too long, contains a character other than printable ASCII, starts or ends with a space, starts with "#", or is the reserved value "earliest"`)
	ErrInvalidEventType  = errors.New(`"type" field contains a forbidden control character or invalid UTF-8`)
	ErrReservedEventType = errors.New(`"type" field uses the reserved value "mercure"`)
	ErrInvalidTopic      = errors.New("topic is too long, or contains a forbidden control character or invalid UTF-8")
	ErrTooManyTopics     = errors.New("too many topics in update")
	ErrMissingTopic      = errors.New("update carries no topic")
	ErrInvalidData       = errors.New(`"data" field is not valid UTF-8`)
)

// quotedError keeps the error bounded whatever the size of the client-provided value.
func quotedError(v string, maxLength int, err error) error {
	if len(v) > maxLength {
		return err
	}

	return fmt.Errorf("%q: %w", v, err)
}

// Validate enforces the publish-side input rules that protect subscribers
// from update forgery and SSE field injection. Hub.Publish calls it, so the
// bundled hub and PublishHandler are already covered.
//
// A caller that builds an Update from untrusted input (e.g. a publisher
// request) and dispatches it through a Transport directly, bypassing
// Hub.Publish, MUST call Validate with the same base URL used for topic matching
// and reject the update on error. The base must be an absolute URL with a host.
// Skipping it lets a CR, LF, or NUL in ID or Type inject arbitrary SSE
// fields into subscribers' streams (CWE-93). Validate also rejects the
// reserved "/.well-known/mercure" topic namespace, so it is meant for
// publisher input, not hub-internal updates such as subscription events.
func (u *Update) Validate(baseURL string) error {
	topics := u.Topics
	if len(topics) == 0 {
		return ErrMissingTopic
	}

	if len(topics) > maxPublishTopics {
		return ErrTooManyTopics
	}

	base, err := wurl.Parse(baseURL)
	if err != nil || base.Hostname() == "" {
		return fmt.Errorf("%w: %q", ErrInvalidBaseURL, baseURL)
	}

	for _, t := range topics {
		// Control characters are forbidden by the protocol; a NUL would also
		// collide with the match cache's topic-list separator.
		if !validProtocolString(t) || len(t) > maxTopicLength {
			return quotedError(t, maxTopicLength, ErrInvalidTopic)
		}

		if addressesReservedNamespace(t, base) {
			return fmt.Errorf("%q: %w", t, ErrReservedTopic)
		}

		// "*" is the reserved wildcard matcher pattern, so a topic literally
		// equal to "*" is not addressable by an Exact subscription; reject it
		// at publication rather than dispatch an unreachable update.
		if t == "*" {
			return fmt.Errorf("%q: %w", t, ErrReservedWildcard)
		}
	}

	// "#" prefixes are reserved for hub-generated fragment IDs and "earliest"
	// for the reserved last-event-id value; accepting either from a publisher
	// would corrupt reconnection cursors.
	if len(u.ID) > maxEventIDLength || !roundTripsAsHeader(u.ID) ||
		strings.HasPrefix(u.ID, "#") || u.ID == EarliestLastEventID {
		return ErrInvalidEventID
	}

	// The type ends up on the wire as an SSE field, so reject all control
	// characters and invalid UTF-8, not only CR/LF/NUL.
	if !validProtocolString(u.Type) {
		return ErrInvalidEventType
	}

	// "mercure" is reserved for hub-generated events (subscription events set
	// it as the SSE event name); a publisher using it could inject forged
	// events into a client listening for that event type.
	if u.Type == reservedEventType {
		return ErrReservedEventType
	}

	// The protocol requires field values to be valid UTF-8; ParseForm does not
	// enforce it, so reject invalid data rather than dispatch it.
	if !utf8.ValidString(u.Data) {
		return ErrInvalidData
	}

	return nil
}

// roundTripsAsHeader reports whether id comes back unchanged in Last-Event-ID:
// browsers send header values as Latin-1 and HTTP parsers trim surrounding
// spaces (RFC 9110, Section 5.5), so only printable ASCII with inner spaces is safe.
func roundTripsAsHeader(id string) bool {
	if id == "" {
		return true
	}

	if id[0] == ' ' || id[len(id)-1] == ' ' {
		return false
	}

	for i := range len(id) {
		if c := id[i]; c < ' ' || c > '~' {
			return false
		}
	}

	return true
}

// Publish broadcasts the given update to all subscribers.
// Publish takes ownership of update: transports may deliver it asynchronously, so callers must
// not modify it, including its Topics slice, after the call. The transport may set its ID.
func (h *Hub) Publish(ctx context.Context, update *Update) error {
	ctx, span := startSpan(ctx, "mercure.publish", trace.WithSpanKind(trace.SpanKindProducer))
	// Deferred so the ID assigned by the transport via AssignUUID lands on the span.
	defer func() {
		if span.IsRecording() {
			span.SetAttributes(update.SpanAttributes()...)
		}

		span.End()
	}()

	if err := update.Validate(h.topicMatcherStore.base()); err != nil {
		if h.logger.Enabled(ctx, slog.LevelInfo) {
			h.logger.LogAttrs(ctx, slog.LevelInfo, "Rejected invalid update", slog.Any("error", err))
		}

		recordSpanError(span, err)

		return err
	}

	ctx = context.WithValue(ctx, UpdateContextKey, update)

	if err := h.transport.Dispatch(ctx, update); err != nil {
		if h.logger.Enabled(ctx, slog.LevelError) {
			h.logger.LogAttrs(ctx, slog.LevelError, "Failed to dispatch update", slog.Any("error", err))
		}

		recordSpanError(span, err)

		return err //nolint:wrapcheck
	}

	h.metrics.UpdatePublished(update)

	if h.logger.Enabled(ctx, slog.LevelDebug) {
		h.logger.LogAttrs(ctx, slog.LevelDebug, "Update published")
	}

	return nil
}

// PublishHandler allows publisher to broadcast updates to all subscribers.
//
//nolint:funlen,gocognit
func (h *Hub) PublishHandler(w http.ResponseWriter, r *http.Request) {
	ctx, span := startSpan(r.Context(), "mercure.publish", trace.WithSpanKind(trace.SpanKindProducer))

	var u *Update
	// Deferred so the ID assigned by the transport via AssignUUID lands on the span.
	defer func() {
		if u != nil && span.IsRecording() {
			span.SetAttributes(u.SpanAttributes()...)
		}

		span.End()
	}()

	r = r.WithContext(ctx)

	var claims *claims

	if h.publisherConfigured {
		var err error

		claims, err = h.authorize(r, true)
		if err != nil || claims == nil {
			h.writeAuthError(w, r, err)

			if err != nil {
				recordSpanError(span, err)
			}

			return
		}
	}

	h.limitRequestBody(w, r)

	if err := r.ParseForm(); err != nil {
		status := http.StatusBadRequest

		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			status = http.StatusRequestEntityTooLarge
		}

		http.Error(w, http.StatusText(status), status)

		return
	}

	// The body arrives at the client's pace, so the token may have expired since authorize.
	if claims != nil {
		if err := jwt.NewValidator().Validate(claims); err != nil {
			err = fmt.Errorf("%w: %w", ErrInvalidJWT, err)
			h.writeAuthError(w, r, err)
			recordSpanError(span, err)

			return
		}
	}

	topics := r.PostForm["topic"]
	if len(topics) == 0 {
		http.Error(w, `Missing "topic" parameter`, http.StatusBadRequest)

		return
	}

	// Reject oversized topic lists before running canDispatch — otherwise
	// an authenticated publisher could force O(topics × matchers)
	// matching work on every request before being rejected by validate.
	if len(topics) > maxPublishTopics {
		http.Error(w, ErrTooManyTopics.Error(), http.StatusBadRequest)

		return
	}

	// Reject cache-key collisions and oversized keys before authorization populates the cache.
	for _, t := range topics {
		if !validProtocolString(t) || len(t) > maxTopicLength {
			http.Error(w, quotedError(t, maxTopicLength, ErrInvalidTopic).Error(), http.StatusBadRequest)

			return
		}
	}

	var retry uint64

	if retryString := r.PostForm.Get("retry"); retryString != "" {
		var err error
		if retry, err = strconv.ParseUint(retryString, 10, 64); err != nil {
			http.Error(w, `Invalid "retry" parameter`, http.StatusBadRequest)

			return
		}
	}

	private := len(r.PostForm["private"]) != 0
	if claims != nil && !claims.authz.grantsAll(h.topicMatcherStore, actionPublish, topics) { //nolint:nestif
		if private {
			h.writeBearerError(w, r, bearerErrInsufficientScope, http.StatusForbidden)

			return
		}

		infoEnabled := h.logger.Enabled(ctx, slog.LevelInfo)
		if h.isBackwardCompatiblyEnabledWith(7) {
			// Like 0.13, the exemption requires a mercure.publish claim, even an empty one.
			if !claims.authz.hasLegacyPublishClaim() {
				h.writeBearerError(w, r, bearerErrInsufficientScope, http.StatusForbidden)

				return
			}

			if infoEnabled {
				h.logger.LogAttrs(ctx, slog.LevelInfo, `Deprecated: posting public updates to topics not granted to the token is deprecated since the version 7 of the protocol, grant the "*" topic to allow publishing on all topics.`)
			}
		} else {
			if infoEnabled {
				h.logger.LogAttrs(ctx, slog.LevelInfo, `Unsupported: posting public updates to topics not granted to the token is not supported anymore, grant the "*" topic to allow publishing on all topics or enable backward compatibility with the version 7 of the protocol.`)
			}

			h.writeBearerError(w, r, bearerErrInsufficientScope, http.StatusForbidden)

			return
		}
	}

	u = &Update{
		Topics:  topics,
		Private: private,
		Debug:   h.debug,
		Event:   Event{r.PostForm.Get("data"), r.PostForm.Get("id"), r.PostForm.Get("type"), retry},
	}

	dispatchCtx := context.WithoutCancel(ctx)

	// Validation, dispatch, logging and metrics live in Hub.Publish.
	if err := h.Publish(dispatchCtx, u); err != nil {
		switch {
		case errors.Is(err, ErrReservedTopic), errors.Is(err, ErrReservedWildcard),
			errors.Is(err, ErrInvalidEventID), errors.Is(err, ErrInvalidEventType),
			errors.Is(err, ErrReservedEventType),
			errors.Is(err, ErrInvalidTopic), errors.Is(err, ErrTooManyTopics),
			errors.Is(err, ErrMissingTopic), errors.Is(err, ErrInvalidData):
			http.Error(w, err.Error(), http.StatusBadRequest)
		default:
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		}

		// Mirror the error onto the handler span too; Hub.Publish's child
		// span already records it, but leaving the parent span as success
		// is misleading.
		recordSpanError(span, err)

		return
	}

	// The body is the update id; the protocol requires this exact media type.
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")

	if _, err := io.WriteString(w, u.ID); err != nil {
		if h.logger.Enabled(ctx, slog.LevelInfo) {
			h.logger.LogAttrs(ctx, slog.LevelInfo, "Failed to write publish response", slog.Any("error", err))
		}

		return
	}
}
