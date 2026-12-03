// Copyright (c) Kévin Dunglas <kevin@dunglas.dev>, https://mercure.rocks
// Licensed under AGPL-3.0-only with the Mercure Library Exception, see COPYRIGHT.

package mercure

import (
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// maximalURLPatterns returns n distinct URL Patterns of the maximum length.
func maximalURLPatterns(n int) []string {
	patterns := make([]string, n)
	for i := range patterns {
		prefix := "https://example.com/" + strconv.Itoa(i) + "/"
		patterns[i] = prefix + strings.Repeat("a", maxPatternLength-len(prefix))
	}

	return patterns
}

func TestAuthorizationDetailsShareTheURLPatternBudget(t *testing.T) {
	t.Parallel()

	tms, err := NewTopicMatcherStore(DefaultTopicMatcherStoreCacheSize)
	require.NoError(t, err)

	// One detail per pattern: the budget spans details.
	details := func(action mercureAction, patterns []string) []authorizationDetail {
		d := make([]authorizationDetail, len(patterns))
		for i, p := range patterns {
			d[i] = authorizationDetail{
				Type:    authorizationDetailTypeMercure,
				Actions: []mercureAction{action},
				Topics:  []detailTopic{{urlPatternMatcher(p)}},
			}
		}

		return d
	}

	fits := maxRequestURLPatternBytes / maxPatternLength

	_, err = validateAuthorizationDetails(tms, details(actionSubscribe, maximalURLPatterns(fits+1)))
	require.ErrorIs(t, err, errMatcherBudgetExceeded)
	require.ErrorIs(t, err, errInvalidAuthorizationDetail)
	assert.Zero(t, tms.urlPatterns.EstimatedSize(), "over-budget token must compile nothing")

	// Details with only unrecognized actions share a budget too.
	_, err = validateAuthorizationDetails(tms, details("other", maximalURLPatterns(fits+1)))
	require.ErrorIs(t, err, errMatcherBudgetExceeded)
	require.ErrorIs(t, err, errInvalidAuthorizationDetail)
	assert.Zero(t, tms.urlPatterns.EstimatedSize(), "over-budget unknown-action token must compile nothing")

	_, err = validateAuthorizationDetails(tms, details(actionSubscribe, maximalURLPatterns(fits)))
	require.NoError(t, err)

	// Publish grants have a budget of their own.
	patterns := maximalURLPatterns(2 * fits)
	_, err = validateAuthorizationDetails(tms, append(details(actionPublish, patterns[:fits]), details(actionSubscribe, patterns[fits:])...))
	require.NoError(t, err)
}
