// Copyright (c) Kévin Dunglas <kevin@dunglas.dev>, https://mercure.rocks
// Licensed under AGPL-3.0-only with the Mercure Library Exception, see COPYRIGHT.

package mercure

import (
	"log/slog"
	"sync"
	"sync/atomic"
	"uuid"

	"go.opentelemetry.io/otel/attribute"
)

// Update represents an update to send to subscribers.
type Update struct {
	// The Server-Sent Event to send.
	Event

	// The topics' Internationalized Resource Identifier (RFC3987) (will most
	// likely be URLs). The first one is the canonical topic; any others are
	// alternate topics. The update is dispatched to subscribers matching
	// either the canonical topic or any alternate; a private update's
	// audience is the union of the audiences of all its topics.
	Topics []string

	// Private updates can only be dispatched to subscribers authorized to receive them.
	Private bool

	// To print debug information
	Debug bool

	// Shared by the subscribers of the update: the same Update may be fanned out from several goroutines.
	eventCache atomic.Pointer[eventCache]
}

// eventCache holds the event serialized once for all the subscribers of an update.
type eventCache struct {
	// event is never changed: a changed copy gets its own cache.
	event Event
	once  sync.Once
	bytes []byte
}

func (u *Update) LogValue() slog.Value {
	attrs := []slog.Attr{
		slog.String("id", u.ID),
		slog.String("type", u.Type),
		slog.Uint64("retry", u.Retry),
		slog.Any("topics", u.Topics),
		slog.Bool("private", u.Private),
	}

	if u.Debug {
		attrs = append(attrs, slog.String("data", u.Data))
	}

	return slog.GroupValue(attrs...)
}

// AssignUUID generates a new UUID an assign it to the given update if no ID is already set.
func (u *Update) AssignUUID() {
	if u.ID == "" {
		u.ID = "urn:uuid:" + uuid.NewV7().String()
	}
}

// SpanAttributes returns the OpenTelemetry attributes describing this update.
func (u *Update) SpanAttributes() []attribute.KeyValue {
	attrs := make([]attribute.KeyValue, 0, 3)
	if u.ID != "" {
		attrs = append(attrs, attribute.String("mercure.update.id", u.ID))
	}

	return append(attrs,
		attribute.StringSlice("mercure.topics", u.Topics),
		attribute.Bool("mercure.private", u.Private),
	)
}

// cacheEvent lets the subscribers of u share its serialized event. It must be called before fan-out.
func (u *Update) cacheEvent() {
	if c := u.eventCache.Load(); c == nil || c.event != u.Event {
		u.eventCache.CompareAndSwap(c, &eventCache{event: u.Event})
	}
}

// serializedEvent returns the update in the text/event-stream format.
func (u *Update) serializedEvent() []byte {
	c := u.eventCache.Load()
	if c == nil || c.event != u.Event {
		return []byte(u.String())
	}

	c.once.Do(func() { c.bytes = []byte(c.event.String()) })

	return c.bytes
}
