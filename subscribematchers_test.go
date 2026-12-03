// Copyright (c) Kévin Dunglas <kevin@dunglas.dev>, https://mercure.rocks
// Licensed under AGPL-3.0-only with the Mercure Library Exception, see COPYRIGHT.

package mercure

import (
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseMatchersExact(t *testing.T) {
	t.Parallel()

	h := createDummy(t)

	// Bare "match" defaults to the Exact matcher type.
	query := url.Values{"match": {"foo", "bar"}}
	matchers, err := h.parseMatchers(query, false)
	require.NoError(t, err)

	assert.Len(t, matchers, 2)
	assert.Equal(t, MatcherTypeExact, matchers[0].Type)
	assert.Equal(t, "foo", matchers[0].Pattern)
	assert.Equal(t, MatcherTypeExact, matchers[1].Type)
	assert.Equal(t, "bar", matchers[1].Pattern)
}

func TestParseMatchersExactExplicit(t *testing.T) {
	t.Parallel()

	h := createDummy(t)

	// "match_exact" is the explicit spelling of the default Exact type.
	query := url.Values{"match_exact": {"foo"}}
	matchers, err := h.parseMatchers(query, false)
	require.NoError(t, err)

	require.Len(t, matchers, 1)
	assert.Equal(t, MatcherTypeExact, matchers[0].Type)
	assert.Equal(t, "foo", matchers[0].Pattern)
}

func TestParseMatchersURLPattern(t *testing.T) {
	t.Parallel()

	h := createDummy(t)

	query := url.Values{"match_urlpattern": {"https://example.com/:id"}}
	matchers, err := h.parseMatchers(query, false)
	require.NoError(t, err)

	require.Len(t, matchers, 1)
	assert.Equal(t, MatcherTypeURLPattern, matchers[0].Type)
}

func TestParseMatchersURLPatternAggregateBudget(t *testing.T) {
	t.Parallel()

	tms, err := NewTopicMatcherStore(DefaultTopicMatcherStoreCacheSize)
	require.NoError(t, err)
	h := createDummy(t, WithTopicMatcherStore(tms))
	patterns := make([]string, maxMatcherCount)

	for i := range patterns {
		// Each pattern is valid on its own.
		patterns[i] = "https://example.com/" + strings.Repeat("a", maxPatternLength-22) + string(rune('A'+i))
	}

	_, err = h.parseMatchers(url.Values{"match_urlpattern": patterns}, false)
	require.ErrorIs(t, err, errMatcherBudgetExceeded)

	for _, pattern := range patterns {
		_, cached := tms.urlPatterns.GetIfPresent(tms.base() + topicsKeySeparator + pattern)
		assert.False(t, cached, "reject the entire request before compiling any pattern")
	}

	_, err = h.parseMatchers(url.Values{"match_urlpattern": patterns[:2]}, false)
	require.NoError(t, err, "ordinary multi-pattern subscriptions remain supported")

	exact := make([]string, maxMatcherCount)
	for i := range exact {
		exact[i] = patterns[0]
	}

	_, err = h.parseMatchers(url.Values{"match": exact}, false)
	require.NoError(t, err, "exact matchers do not consume the compilation budget")

	_, err = h.parseMatchers(url.Values{"match_urlpattern": {"https://example.com/([)"}}, false)
	require.ErrorIs(t, err, errInvalidMatcherPattern, "a malformed pattern is invalid, not over budget")
}

// TestParseMatchersCaseSensitive verifies the spec rule: topic matcher query
// parameter names are case-sensitive, and a request using any other parameter
// name in the reserved "match" namespace (an unknown matcher type or a case
// typo of a known name) must be rejected.
func TestParseMatchersCaseSensitive(t *testing.T) {
	t.Parallel()

	h := createDummy(t)

	for _, name := range []string{"MATCH", "Match", "matchurlpattern", "MATCHURLPATTERN", "match_exactly", "matchRegexp"} {
		_, err := h.parseMatchers(url.Values{name: {"foo"}}, false)
		assert.ErrorIs(t, err, errUnknownMatcherParam, name)
	}
}

// The parameter name comes from the client, and the error is written back to it.
func TestParseMatchersUnknownParamErrorIsBounded(t *testing.T) {
	t.Parallel()

	h := createDummy(t)

	_, err := h.parseMatchers(url.Values{"match" + strings.Repeat("\x01", 1<<20): {"x"}}, false)
	require.ErrorIs(t, err, errUnknownMatcherParam)
	assert.Equal(t, errUnknownMatcherParam.Error(), err.Error())

	_, err = h.parseMatchers(url.Values{"matchRegexp": {"x"}}, false)
	require.ErrorIs(t, err, errUnknownMatcherParam)
	assert.Contains(t, err.Error(), `"matchRegexp"`)
}

// TestParseMatchersTopicRejectedInModernMode verifies the deprecated v8 "topic"
// query parameter is rejected outside compatibility mode, with a migration
// hint pointing at "match".
func TestParseMatchersTopicRejectedInModernMode(t *testing.T) {
	t.Parallel()

	h := createDummy(t)

	_, err := h.parseMatchers(url.Values{"topic": {"foo"}}, false)
	require.ErrorIs(t, err, errUnknownMatcherParam)

	_, err = h.parseMatchers(url.Values{"topic": {"foo"}, "last_event_id": {"a"}}, false)
	assert.ErrorIs(t, err, errUnknownMatcherParam)
}

func TestParseMatchersInvalidURLPattern(t *testing.T) {
	t.Parallel()

	h := createDummy(t)

	_, err := h.parseMatchers(url.Values{"match_urlpattern": {"{unclosed"}}, false)
	require.Error(t, err)
}

func TestParseMatchersInvalidValue(t *testing.T) {
	t.Parallel()

	h := createDummy(t)

	// Covers C0 (NUL, LF), DEL (U+007F), a C1 control (U+0085, valid UTF-8 but
	// a control character) and invalid UTF-8 (\xff).
	for _, v := range []string{"foo\x00bar", "foo\nbar", "\x7f", "\u0085", "\xff"} {
		_, err := h.parseMatchers(url.Values{"match": {v}}, false)
		assert.ErrorIs(t, err, errInvalidMatcherValue)
	}
}

func TestParseMatchersLimits(t *testing.T) {
	t.Parallel()

	h := createDummy(t)

	tooMany := make([]string, maxMatcherCount+1)
	for i := range tooMany {
		tooMany[i] = "foo"
	}

	_, err := h.parseMatchers(url.Values{"match": tooMany}, false)
	require.ErrorIs(t, err, errTooManyMatchers)

	_, err = h.parseMatchers(url.Values{"match": {strings.Repeat("a", maxPatternLength+1)}}, false)
	require.ErrorIs(t, err, errPatternTooLong)
}

func TestParseMatchersDoNotRetainTheBody(t *testing.T) {
	t.Parallel()

	h := createDummy(t)

	body := "match_urlpattern=/books/:id&match=/books/1&padding=" + strings.Repeat("a", 1<<20)
	query, err := url.ParseQuery(body)
	require.NoError(t, err)

	matchers, err := h.parseMatchers(query, false)
	require.NoError(t, err)
	require.Len(t, matchers, 2)

	for _, m := range matchers {
		assert.False(t, aliases(string(m.Type), body), m)
		assert.False(t, aliases(m.Pattern, body), m)
	}
}

// Each matcher becomes the topic of a subscription event, percent-encoded, so
// their total length is bounded when the hub dispatches these events.
func TestParseMatchersSubscriptionEventsBudget(t *testing.T) {
	t.Parallel()

	// "<" is percent-encoded as "%3C" in the topics of subscription events.
	long := make([]string, maxMatcherCount)
	for i := range long {
		long[i] = strconv.Itoa(i) + strings.Repeat("<", maxPatternLength-3)
	}

	_, err := createDummy(t).parseMatchers(url.Values{"match": long}, false)
	require.NoError(t, err)

	h := createDummy(t, WithSubscriptions())

	_, err = h.parseMatchers(url.Values{"match": long}, false)
	require.ErrorIs(t, err, errSubscriptionEventsTooLong)

	_, err = h.parseMatchers(url.Values{"match": long[:1]}, false)
	require.NoError(t, err, "any single matcher fits")

	_, err = h.parseMatchers(url.Values{"match": long[:2]}, false)
	require.ErrorIs(t, err, errSubscriptionEventsTooLong, "the budget counts percent-encoded bytes")

	prefix := len(escapeMatcher(TopicMatcher{Type: MatcherTypeExact}))

	atBudget := make([]string, 4)
	for i := range atBudget {
		atBudget[i] = strconv.Itoa(i) + strings.Repeat("a", maxSubscriptionEventsMatchersLength/4-prefix-1)
	}

	_, err = h.parseMatchers(url.Values{"match": atBudget}, false)
	require.NoError(t, err, "exactly at the budget")

	atBudget[3] += "a"
	_, err = h.parseMatchers(url.Values{"match": atBudget}, false)
	require.ErrorIs(t, err, errSubscriptionEventsTooLong, "one byte over the budget")

	ordinary := make([]string, maxMatcherCount)
	for i := range ordinary {
		ordinary[i] = "https://example.com/rooms/" + strconv.Itoa(i) + "/messages/:id"
	}

	_, err = h.parseMatchers(url.Values{"match_urlpattern": ordinary}, false)
	require.NoError(t, err)
}

// TestParseMatchersURLPatternRelativeAccepted exercises the spec rule that
// allows relative URL patterns (anchored at the hub URL). This shape is also
// used by the hub's own subscription-events stream.
func TestParseMatchersURLPatternRelativeAccepted(t *testing.T) {
	t.Parallel()

	h := createDummy(t)

	query := url.Values{"match_urlpattern": {"/.well-known/mercure/subscriptions/:match_type/:match/:subscriber"}}
	matchers, err := h.parseMatchers(query, false)
	require.NoError(t, err)
	require.Len(t, matchers, 1)
	assert.Equal(t, MatcherTypeURLPattern, matchers[0].Type)
}

func TestParseMatchersMissing(t *testing.T) {
	t.Parallel()

	h := createDummy(t)

	query := url.Values{"other": {"value"}}
	_, err := h.parseMatchers(query, false)
	assert.ErrorIs(t, err, errMissingMatcher)
}

func TestParseMatchersNonMatcherParamsIgnored(t *testing.T) {
	t.Parallel()

	h := createDummy(t)

	query := url.Values{
		"match":         {"foo"},
		"authorization": {"jwt"},
		"last_event_id": {"id"},
	}

	matchers, err := h.parseMatchers(query, false)
	require.NoError(t, err)

	assert.Len(t, matchers, 1)
}
