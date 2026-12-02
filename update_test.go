// Copyright (c) Kévin Dunglas <kevin@dunglas.dev>, https://mercure.rocks
// Licensed under AGPL-3.0-only with the Mercure Library Exception, see COPYRIGHT.

package mercure

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAssignUUID(t *testing.T) {
	t.Parallel()

	u := &Update{
		Topics:  []string{"foo"},
		Private: true,
		Retry:   3,
	}
	u.AssignUUID()

	assert.Equal(t, []string{"foo"}, u.Topics)
	assert.True(t, u.Private)
	assert.Equal(t, uint64(3), u.Retry)
	assert.True(t, strings.HasPrefix(u.ID, "urn:uuid:"))

	_, err := uuid.Parse(strings.TrimPrefix(u.ID, "urn:uuid:"))
	require.NoError(t, err)
}

// TestUpdateJSON guards the wire format used by bolt/redis history: the
// canonical topic and its alternates round-trip as a single "Topics" array,
// matching the 0.x shape exactly.
func TestUpdateJSON(t *testing.T) {
	t.Parallel()

	legacy := `{"Data":"d","ID":"i","Type":"t","Retry":3,"Topics":["https://example.com/a","https://example.com/b"],"Private":true,"Debug":false}`

	var u *Update

	require.NoError(t, json.Unmarshal([]byte(legacy), &u))
	assert.Equal(t, []string{"https://example.com/a", "https://example.com/b"}, u.Topics)
	assert.Equal(t, "d", u.Data)
	assert.Equal(t, "i", u.ID)
	assert.Equal(t, "t", u.Type)
	assert.Equal(t, uint64(3), u.Retry)
	assert.True(t, u.Private)

	out, err := json.Marshal(u)
	require.NoError(t, err)
	assert.JSONEq(t, legacy, string(out))
}

func TestLogUpdate(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer

	logger := slog.New(slog.NewJSONHandler(&buf, nil))

	u := &Update{
		Topics:  []string{"https://example.com/foo"},
		Private: true,
		Debug:   true,
		ID:      "a", Retry: 3, Data: "bar", Type: "baz",
	}

	logger.Info("test", slog.Any("update", u))

	log := buf.String()
	assert.Contains(t, log, `"id":"a"`)
	assert.Contains(t, log, `"type":"baz"`)
	assert.Contains(t, log, `"retry":3`)
	assert.Contains(t, log, `"topics":["https://example.com/foo"]`)
	assert.Contains(t, log, `"private":true`)
	assert.Contains(t, log, `"data":"bar"`)
}

func TestSerializedEventIsShared(t *testing.T) {
	t.Parallel()

	u := &Update{ID: "a", Data: "line1\nline2"}
	u.cacheEvent()

	var wg sync.WaitGroup

	events := make([][]byte, 8)
	for i := range events {
		wg.Go(func() { events[i] = u.serializedEvent() })
	}

	wg.Wait()

	for _, e := range events {
		assert.Equal(t, u.String(), string(e))
		assert.Same(t, &events[0][0], &e[0])
	}
}

// copyUpdate copies u field by field, as a value copy would, without go vet flagging it.
func copyUpdate(u *Update) *Update {
	c := &Update{Event: u.Event, Topics: u.Topics, Private: u.Private, Debug: u.Debug}
	c.eventCache.Store(u.eventCache.Load())

	return c
}

func subscribeToA(t *testing.T, hub *Hub) *LocalSubscriber {
	t.Helper()

	s := NewLocalSubscriber("", slog.Default(), &TopicMatcherStore{})
	s.setMatchers(stringsToExactMatchers([]string{"https://example.com/a"}), stringsToExactMatchers(nil))
	require.NoError(t, hub.transport.AddSubscriber(t.Context(), s))

	return s
}

// Subscribers of a published update share its serialized event.
func TestPublishSharesSerializedEvent(t *testing.T) {
	t.Parallel()

	hub := createDummy(t)
	s1, s2 := subscribeToA(t, hub), subscribeToA(t, hub)

	require.NoError(t, hub.Publish(t.Context(), &Update{Topics: []string{"https://example.com/a"}, ID: "a", Data: "a"}))

	e1, e2 := (<-s1.Receive()).serializedEvent(), (<-s2.Receive()).serializedEvent()
	assert.Equal(t, "id: a\ndata: a\n\n", string(e1))
	assert.Same(t, &e1[0], &e2[0])
}

// A copy of a published update, changed then published, must not send the
// original's event, and its subscribers share its own.
func TestPublishChangedCopy(t *testing.T) {
	t.Parallel()

	hub := createDummy(t)
	s1, s2 := subscribeToA(t, hub), subscribeToA(t, hub)

	u := &Update{Topics: []string{"https://example.com/a"}, ID: "a", Data: "a"}
	require.NoError(t, hub.Publish(t.Context(), u))

	for _, s := range []*LocalSubscriber{s1, s2} {
		assert.Equal(t, "id: a\ndata: a\n\n", string((<-s.Receive()).serializedEvent()))
	}

	c := copyUpdate(u)
	c.ID, c.Data = "b", "b"

	require.NoError(t, hub.Publish(t.Context(), c))

	e1, e2 := (<-s1.Receive()).serializedEvent(), (<-s2.Receive()).serializedEvent()
	assert.Equal(t, "id: b\ndata: b\n\n", string(e1))
	assert.Same(t, &e1[0], &e2[0])
	assert.NotSame(t, u.eventCache.Load(), c.eventCache.Load())
}

// Publishing the same update from several goroutines must not race on its cache.
func TestConcurrentFirstPublish(t *testing.T) {
	t.Parallel()

	hub := createDummy(t)
	subscribers := []*LocalSubscriber{subscribeToA(t, hub), subscribeToA(t, hub)}
	u := &Update{Topics: []string{"https://example.com/a"}, ID: "a", Data: "a"}

	var wg sync.WaitGroup

	for range 2 {
		wg.Go(func() { assert.NoError(t, hub.Publish(t.Context(), u)) })
	}

	for _, s := range subscribers {
		for range 2 {
			assert.Equal(t, "id: a\ndata: a\n\n", string((<-s.Receive()).serializedEvent()))
		}
	}

	wg.Wait()
}

// Copying a published update must not race with its serialization by subscribers.
func TestCopyUpdateDuringSerialization(t *testing.T) {
	t.Parallel()

	hub := createDummy(t)
	s := subscribeToA(t, hub)

	u := &Update{Topics: []string{"https://example.com/a"}, ID: "a", Data: "a"}
	require.NoError(t, hub.Publish(t.Context(), u))

	received := <-s.Receive()

	var wg sync.WaitGroup

	wg.Go(func() { received.serializedEvent() })

	c := copyUpdate(u)

	wg.Wait()

	assert.Equal(t, u.String(), string(c.serializedEvent()))
}

// Publishing an update again, to more subscribers, must not race with its serialization by earlier ones.
func TestRepublishDuringSerialization(t *testing.T) {
	t.Parallel()

	hub := createDummy(t)
	s := subscribeToA(t, hub)

	u := &Update{Topics: []string{"https://example.com/a"}, ID: "a", Data: "a"}
	require.NoError(t, hub.Publish(t.Context(), u))

	received := <-s.Receive()

	subscribeToA(t, hub)

	var wg sync.WaitGroup

	wg.Go(func() { received.serializedEvent() })
	require.NoError(t, hub.Publish(t.Context(), u))
	wg.Wait()
}
