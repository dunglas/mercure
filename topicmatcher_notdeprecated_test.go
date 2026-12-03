// Copyright (c) Kévin Dunglas <kevin@dunglas.dev>, https://mercure.rocks
// Licensed under AGPL-3.0-only with the Mercure Library Exception, see COPYRIGHT.

//go:build !deprecated_topic

package mercure

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMatchDeprecatedStub(t *testing.T) {
	t.Parallel()

	tms, err := NewTopicMatcherStore(0)
	require.NoError(t, err)

	// Without the deprecated_topic build tag, v8 matchers never match.
	m := TopicMatcher{Type: deprecatedMatcherTypeName, Pattern: "foo"}
	assert.False(t, tms.matches([]string{"foo"}, m))
}
