// Copyright (c) Kévin Dunglas <kevin@dunglas.dev>, https://mercure.rocks
// Licensed under AGPL-3.0-only with the Mercure Library Exception, see COPYRIGHT.

//go:build deprecated_topic

package mercure

import (
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func stringsToDeprecatedMatchers(patterns []string) []TopicMatcher {
	out := make([]TopicMatcher, len(patterns))
	for i, p := range patterns {
		out[i] = TopicMatcher{Type: deprecatedMatcherTypeName, Pattern: p}
	}

	return out
}

// TestMatchAlternateTopics covers the v8 rules: URI Template selectors and
// alternate topics — an update is receivable when any of its topics
// (canonical or alternate) matches a subscriber selector.
func TestMatchAlternateTopics(t *testing.T) {
	t.Parallel()

	tms, err := NewTopicMatcherStore(0)
	require.NoError(t, err)

	s := NewLocalSubscriber("", slog.Default(), tms)
	s.setMatchers(
		stringsToDeprecatedMatchers([]string{"https://example.com/no-match", "https://example.com/books/{id}"}),
		stringsToDeprecatedMatchers([]string{"https://example.com/users/foo/{?topic}"}),
	)

	// URI Template selectors keep working for v8 subscribers.
	assert.True(t, s.Match(&Update{Topics: []string{"https://example.com/books/1"}}))
	assert.False(t, s.Match(&Update{Topics: []string{"https://example.com/books/1"}, Private: true}))

	// The alternate topic does not match the private selector.
	assert.False(t, s.Match(testUpdate(&Update{Private: true},
		"https://example.com/books/1", "https://example.com/users/bar/?topic=https%3A%2F%2Fexample.com%2Fbooks%2F1")))

	// The alternate topic matches the private selector.
	assert.True(t, s.Match(testUpdate(&Update{Private: true},
		"https://example.com/books/1", "https://example.com/users/foo/?topic=https%3A%2F%2Fexample.com%2Fbooks%2F1")))
}
