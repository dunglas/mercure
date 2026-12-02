package mercure

import (
	"bytes"
	"log/slog"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDispatch(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	topic := "https://example.com"
	s := NewLocalSubscriber("1", slog.Default(), &TopicMatcherStore{})
	s.setMatchers(stringsToExactMatchers([]string{topic}), nil)

	defer s.Disconnect()

	// Dispatch must be non-blocking
	// Messages coming from the history can be sent after live messages, but must be received first
	s.Dispatch(ctx, &Update{Topics: []string{topic}, ID: "3"}, false)
	s.Dispatch(ctx, &Update{Topics: []string{topic}, ID: "1"}, true)
	s.Dispatch(ctx, &Update{Topics: []string{topic}, ID: "4"}, false)
	s.Dispatch(ctx, &Update{Topics: []string{topic}, ID: "2"}, true)
	s.HistoryDispatched("")

	s.Ready(ctx)

	for i := 1; i <= 4; i++ {
		if u, ok := <-s.Receive(); ok && u != nil {
			assert.Equal(t, strconv.Itoa(i), u.ID)
		}
	}
}

func TestDisconnect(t *testing.T) {
	t.Parallel()

	s := NewLocalSubscriber("", slog.Default(), &TopicMatcherStore{})
	s.Disconnect()
	// can be called two times without crashing
	s.Disconnect()

	assert.False(t, s.Dispatch(t.Context(), &Update{}, false))
}

func TestLogSubscriber(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer

	logger := slog.New(slog.NewJSONHandler(&buf, nil))

	s := NewLocalSubscriber("123", logger, &TopicMatcherStore{})
	s.setMatchers(stringsToExactMatchers([]string{"https://example.com/bar"}), stringsToExactMatchers([]string{"https://example.com/foo"}))

	logger.Info("test", slog.Any("subscriber", s))

	log := buf.String()
	assert.Contains(t, log, `"last_event_id":"123"`)
	assert.Contains(t, log, `"allowed_private_matchers":["exact:https://example.com/foo"]`)
	assert.Contains(t, log, `"subscribed_matchers":["exact:https://example.com/bar"]`)
}

func TestMatchTopic(t *testing.T) {
	t.Parallel()

	tms, err := NewTopicMatcherStore(0)
	require.NoError(t, err)

	s := NewLocalSubscriber("", slog.Default(), tms)
	s.setMatchers([]TopicMatcher{
		{Type: MatcherTypeExact, Pattern: "https://example.com/no-match"},
		{Type: MatcherTypeURLPattern, Pattern: "https://example.com/books/:id"},
	}, []TopicMatcher{
		{Type: MatcherTypeURLPattern, Pattern: "https://example.com/users/foo/*"},
	})

	assert.False(t, s.Match(&Update{Topics: []string{"https://example.com/not-subscribed"}}))
	assert.False(t, s.Match(&Update{Topics: []string{"https://example.com/not-subscribed"}, Private: true}))
	assert.False(t, s.Match(&Update{Topics: []string{"https://example.com/no-match"}, Private: true}))
	assert.False(t, s.Match(&Update{Topics: []string{"https://example.com/books/1"}, Private: true}))

	assert.True(t, s.Match(&Update{Topics: []string{"https://example.com/books/1"}}))
	assert.True(t, s.Match(&Update{Topics: []string{"https://example.com/no-match"}}))
}

func TestMatchTopicDoesNotRecompileEvictedPatterns(t *testing.T) {
	t.Parallel()

	tms, err := NewTopicMatcherStore(DefaultTopicMatcherStoreCacheSize)
	require.NoError(t, err)

	subscribed := urlPatternMatcher("https://example.com/books/:id")
	private := urlPatternMatcher("https://example.com/books/1")

	s := NewLocalSubscriber("", slog.Default(), tms)
	s.setMatchers([]TopicMatcher{subscribed, exactMatcher("https://example.com/foo")}, []TopicMatcher{private})

	// Other subscribers' patterns evicted these ones.
	tms.urlPatterns.InvalidateAll()

	assert.True(t, s.Match(&Update{Topics: []string{"https://example.com/books/1"}, Private: true}))
	assert.False(t, s.Match(&Update{Topics: []string{"https://example.com/books/2"}, Private: true}))
	assert.True(t, s.Match(&Update{Topics: []string{"https://example.com/books/2"}}))
	assert.True(t, s.Match(&Update{Topics: []string{"https://example.com/foo"}}))

	for _, m := range []TopicMatcher{subscribed, private} {
		_, compiled := tms.urlPatterns.GetIfPresent(tms.base() + topicsKeySeparator + m.Pattern)
		assert.False(t, compiled, m.Pattern)
	}
}

func TestSubscriberPinsAtMostTheRequestWeight(t *testing.T) {
	t.Parallel()

	tms, err := NewTopicMatcherStore(DefaultTopicMatcherStoreCacheSize)
	require.NoError(t, err)

	fits := int(maxRequestPatternWeight / (uint64(len(tms.base())) + urlPatternWeight(maximalURLPatterns(1)[0])))
	patterns := maximalURLPatterns(fits + 1)

	grants := make([]TopicMatcher, len(patterns))
	for i, p := range patterns {
		grants[i] = urlPatternMatcher(p)
	}

	s := NewLocalSubscriber("", slog.Default(), tms)
	s.setMatchers([]TopicMatcher{urlPatternMatcher("https://example.com/*")}, grants)

	require.Len(t, s.allowedPrivatePrograms, len(grants))

	for i := range fits {
		assert.Equal(t, grants[i], s.allowedPrivatePrograms[i].matcher)
	}

	assert.Zero(t, s.allowedPrivatePrograms[fits], "over the budget")

	lastTopic := "https://example.com/" + strconv.Itoa(fits) + "/" + strings.Repeat("a", maxPatternLength-len("https://example.com/"+strconv.Itoa(fits)+"/"))
	assert.True(t, s.Match(&Update{Topics: []string{lastTopic}, Private: true}))
}

func TestSubscriberDoesNotBlockWhenChanIsFull(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	s := NewLocalSubscriber("", slog.Default(), &TopicMatcherStore{})
	s.Ready(ctx)

	for i := 0; i <= outBufferLength; i++ {
		s.Dispatch(ctx, &Update{}, false)
	}

	for range s.Receive() { //nolint:revive
	}
}

func TestLocalSubscriberQueue(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	s := NewLocalSubscriber("", slog.Default(), &TopicMatcherStore{})
	s.Ready(ctx)

	_, ok := s.Next()
	assert.False(t, ok)

	require.True(t, s.Dispatch(ctx, &Update{ID: "a"}, false))
	require.True(t, s.Dispatch(ctx, &Update{ID: "b"}, false))
	assert.Equal(t, 2, s.Pending())

	_, open := <-s.Notify()
	assert.True(t, open)

	u, _ := s.Next()
	assert.Equal(t, "a", u.ID)
	u, _ = s.Next()
	assert.Equal(t, "b", u.ID)

	select {
	case <-s.Notify():
		assert.Fail(t, "one notification covers all the queued updates")
	default:
	}

	require.True(t, s.Dispatch(ctx, &Update{ID: "c"}, false))
	<-s.Notify()
	s.Disconnect()

	_, open = <-s.Notify()
	assert.False(t, open)

	u, ok = s.Next()
	require.True(t, ok, "updates queued before the disconnection stay readable")
	assert.Equal(t, "c", u.ID)
}

func TestLocalSubscriberQueueFull(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	s := NewLocalSubscriber("", slog.Default(), &TopicMatcherStore{})
	s.Ready(ctx)

	for i := range outBufferLength {
		require.True(t, s.Dispatch(ctx, &Update{ID: strconv.Itoa(i)}, false))
	}

	assert.False(t, s.Dispatch(ctx, &Update{}, false))
	assert.True(t, s.disconnected.Load())
	assert.Equal(t, outBufferLength, s.Pending())

	u, _ := s.Next()
	assert.Equal(t, "0", u.ID)
}

func TestReadyDisconnectsWhenQueueIsFull(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	s := NewLocalSubscriber("", slog.Default(), &TopicMatcherStore{})
	require.True(t, s.Dispatch(ctx, &Update{ID: "live"}, false))

	for range outBufferLength {
		require.True(t, s.Dispatch(ctx, &Update{}, true))
	}

	assert.Zero(t, s.Ready(ctx))
	assert.True(t, s.disconnected.Load())
}

func TestReceiveTakesQueuedUpdates(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	s := NewLocalSubscriber("", slog.Default(), &TopicMatcherStore{})
	s.Ready(ctx)
	require.True(t, s.Dispatch(ctx, &Update{ID: "a"}, false))

	c := s.Receive()
	require.True(t, s.Dispatch(ctx, &Update{ID: "b"}, false))
	assert.Equal(t, 2, s.Pending())
	s.Disconnect()

	var ids []string
	for u := range c {
		ids = append(ids, u.ID)
	}

	assert.Equal(t, []string{"a", "b"}, ids)
}

func TestLiveQueueBoundedBeforeReady(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	s := NewLocalSubscriber("", slog.Default(), &TopicMatcherStore{})
	require.True(t, s.Dispatch(ctx, &Update{ID: "history"}, true))

	for i := 1; i < outBufferLength; i++ {
		require.True(t, s.Dispatch(ctx, &Update{}, false))
	}

	assert.False(t, s.Dispatch(ctx, &Update{}, false))
	assert.True(t, s.disconnected.Load())
	assert.Len(t, s.liveQueue, outBufferLength-1)
	assert.Zero(t, s.Ready(ctx))
}

// Subscription events are private updates whose topics the client sizes: a
// stream whose grants exclude them must not run its own URL Patterns on them.
func TestMatchTopicsChecksGrantsFirst(t *testing.T) {
	t.Parallel()

	tms, err := NewTopicMatcherStore(100)
	require.NoError(t, err)

	const pattern = "/.well-known/mercure/subscriptions/*"

	topics := []string{"/.well-known/mercure/subscriptions/exact/foo/urn%3Auuid%3Abar"}
	key := matchCacheKey{Base: tms.base(), Type: MatcherTypeURLPattern, Pattern: pattern, Topics: topics[0]}

	for _, grants := range [][]TopicMatcher{nil, stringsToExactMatchers([]string{"https://example.com/unrelated"})} {
		s := NewLocalSubscriber("", slog.Default(), tms)
		s.setMatchers([]TopicMatcher{{Type: MatcherTypeURLPattern, Pattern: pattern}}, grants)

		assert.False(t, s.MatchTopics(topics, true))

		_, evaluated := tms.matchCache.GetIfPresent(key)
		assert.False(t, evaluated)
	}

	s := NewLocalSubscriber("", slog.Default(), tms)
	s.setMatchers([]TopicMatcher{{Type: MatcherTypeURLPattern, Pattern: pattern}}, []TopicMatcher{{Type: MatcherTypeURLPattern, Pattern: pattern}})

	assert.True(t, s.MatchTopics(topics, true))
	assert.True(t, s.MatchTopics(topics, false))
}
