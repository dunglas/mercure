// Copyright (c) Kévin Dunglas <kevin@dunglas.dev>, https://mercure.rocks
// Licensed under AGPL-3.0-only with the Mercure Library Exception, see COPYRIGHT.

//go:build deprecated_topic

package mercure

import (
	"regexp/syntax"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/yosida95/uritemplate/v3"
)

func deprecatedMatcher(pattern string) TopicMatcher {
	return TopicMatcher{Type: deprecatedMatcherTypeName, Pattern: pattern}
}

func TestMatchDeprecated(t *testing.T) {
	t.Parallel()

	tms, err := NewTopicMatcherStore(DefaultTopicMatcherStoreCacheSize)
	require.NoError(t, err)

	// v8 rules: exact comparison first, then URI Template fallback.
	assert.True(t, tms.matches([]string{"foo"}, deprecatedMatcher("foo")))
	assert.False(t, tms.matches([]string{"foo"}, deprecatedMatcher("bar")))
	assert.True(t, tms.matches([]string{"https://example.com/foo/bar"}, deprecatedMatcher("https://example.com/{foo}/bar")))
	assert.False(t, tms.matches([]string{"https://example.com/foo/bar/baz"}, deprecatedMatcher("https://example.com/{foo}/bar")))
	assert.True(t, tms.matches([]string{"https://example.com/kevin/dunglas"}, deprecatedMatcher("https://example.com/{firstname}/{lastname}")))
	assert.True(t, tms.matches([]string{"https://example.com/foo/bar"}, deprecatedMatcher("*")))

	// A selector that is not a valid URI Template falls back to exact-only.
	assert.False(t, tms.matches([]string{"foo"}, deprecatedMatcher("{invalid")))

	assert.True(t, tms.matches([]string{"https://example.com/users/1/x..y/inbox?a=../b#../c"}, deprecatedMatcher("https://example.com/users/1/{+rest}")))
	// Only the scheme's colon starts a path segment.
	assert.True(t, tms.matches([]string{"https://example.com/users/1/a:../inbox"}, deprecatedMatcher("https://example.com/users/1/{+rest}")))

	// So does one whose regexp exceeds Go's repeat limit, instead of panicking.
	tooManyVariables := "/{" + strings.Repeat("a,", 1100) + "a}"
	assert.False(t, tms.matches([]string{"/foo"}, deprecatedMatcher(tooManyVariables)))
	assert.True(t, tms.matches([]string{tooManyVariables}, deprecatedMatcher(tooManyVariables)))
	r, cached := tms.templateCache.GetIfPresent(tooManyVariables)
	require.True(t, cached, "failed compilations must not repeat on every publish")
	assert.Nil(t, r.value)
	assert.False(t, tms.matches([]string{"/bar"}, deprecatedMatcher(tooManyVariables)))

	// Template match results are cached, scoped to the resolution base URL.
	_, found := tms.matchCache.GetIfPresent(matchCacheKey{
		Base:    tms.base(),
		Type:    deprecatedMatcherTypeName,
		Pattern: "https://example.com/{foo}/bar",
		Topics:  "https://example.com/foo/bar",
	})
	assert.True(t, found)
}

// URL Patterns see a topic after dot-segment removal; a template matching the raw
// string would authorize or deliver it under another prefix.
func TestMatchDeprecatedAgreesWithURLPatternOnDotSegments(t *testing.T) {
	t.Parallel()

	tms, err := NewTopicMatcherStore(DefaultTopicMatcherStoreCacheSize)
	require.NoError(t, err)

	for _, c := range []struct{ topic, template, urlPattern string }{
		{"https://example.com/users/1/../2/inbox", "https://example.com/users/1/{+rest}", "https://example.com/users/2/*"},
		{"https://example.com/users/1/%2e%2E/2/inbox", "https://example.com/users/1/{a}/{b}/{c}", "https://example.com/users/2/*"},
		{"https://example.com/users/1/.%2e/2/inbox", "https://example.com/users/1/{+rest}", "https://example.com/users/2/*"},
		{"https://example.com/users/2/inbox/../../1/x", "https://example.com/users/2/{+rest}", "https://example.com/users/1/*"},
		{"https://example.com/users/2/./../1", "https://example.com/users/2/{+rest}", "https://example.com/users/1"},
		{"https://example.com/users/1/..", "https://example.com/users/1/{id}", "https://example.com/users/"},
		{"http:../inbox", "http:{id}/inbox", "/inbox"},
		{"http:%2e%2E/inbox", "http:{id}/inbox", "/inbox"},
		{"http:.%2e/inbox", "http:{+rest}", "/inbox"},
	} {
		require.True(t, tms.matches([]string{c.topic}, TopicMatcher{Type: MatcherTypeURLPattern, Pattern: c.urlPattern}), c.topic)
		assert.False(t, tms.matches([]string{c.topic}, deprecatedMatcher(c.template)), c.topic)
		assert.True(t, tms.matches([]string{c.topic}, deprecatedMatcher(c.topic)), "an exact selector still matches")
	}
}

// Not parallel: allocation counts are process-wide.
func TestMatchDeprecatedSkipsDotSegmentScanOnMismatch(t *testing.T) {
	tms, err := NewTopicMatcherStore(DefaultTopicMatcherStoreCacheSize)
	require.NoError(t, err)

	tms.matchCache = nil
	topics := []string{"https://example.com/users/%41/%42"}
	m := deprecatedMatcher("https://example.com/books/{id}")

	require.False(t, tms.matchDeprecated(topics, m, nil))
	assert.Zero(t, testing.AllocsPerRun(1000, func() { tms.matchDeprecated(topics, m, nil) }))
}

func TestTemplateCacheBoundedByWeight(t *testing.T) {
	t.Parallel()

	tms, err := NewTopicMatcherStore(10_000)
	require.NoError(t, err)

	for i := range 20 {
		pattern := "/" + strconv.Itoa(i) + strings.Repeat("{+v}", 256)
		require.NotNil(t, tms.getRegexp(pattern))
	}

	// Counting entries would have retained all 20, some 4 MB under a 1 MB budget.
	assert.Less(t, tms.templateCache.EstimatedSize(), 20)
	assert.LessOrEqual(t, compiledCacheWeight(tms.templateCache), tms.compiledCacheWeight)
}

// The estimate must bound the cached weight, or the request budget would undercount.
func TestURITemplateWeightBoundsCompiledWeight(t *testing.T) {
	t.Parallel()

	for _, pattern := range []string{
		"https://example.com/books/{id}",
		"https://example.com/{+path}{?q,lang}",
		"{/a,b,c,d,e,f,g,h}",
		"{;a*}{#b*}{.c}{&d*}",
		"/" + strings.Repeat("{a*}", 200),
		"/" + strings.Repeat("{+a*}", 200),
		"/" + strings.Repeat("{#a*}", 200),
		"/" + strings.Repeat("{;a}", 200),
		"{" + strings.Repeat("a,", 600) + "a}",
		"{;" + strings.Repeat("a,", 600) + "a}",
		"https://example.com/" + strings.Repeat("x", 3000) + "{a}",
	} {
		tpl, err := uritemplate.New(pattern)
		require.NoError(t, err)

		r := templateRegexp(tpl)
		require.NotNil(t, r)
		assert.GreaterOrEqual(t, uriTemplateWeight(pattern), uint64(len(pattern))+templateWeight(r), "%.40s", pattern)
	}
}

func TestURITemplateTooComplexRejectedBeforeCompiling(t *testing.T) {
	t.Parallel()

	tms, err := NewTopicMatcherStore(DefaultTopicMatcherStoreCacheSize)
	require.NoError(t, err)

	pattern := "/" + strings.Repeat("{a*}", 1000)
	require.ErrorIs(t, tms.validateDeprecated(pattern), errURITemplateTooComplex)

	r, cached := tms.templateCache.GetIfPresent(pattern)
	require.True(t, cached, "the refusal is cached like failed compilations")
	assert.Nil(t, r.value)
	assert.False(t, tms.matchDeprecated([]string{"/x"}, deprecatedMatcher(pattern), nil))
	assert.True(t, tms.matchDeprecated([]string{pattern}, deprecatedMatcher(pattern), nil), "exact comparison still applies")
}

func TestRegexpWeightCountsRepeatedRuneTables(t *testing.T) {
	t.Parallel()

	for _, pattern := range []string{`\pL{100}`, `\pL{100,}`} {
		re, err := syntax.Parse(pattern, syntax.Perl)
		require.NoError(t, err)

		_, runes := regexpSize(re)
		assert.GreaterOrEqual(t, runes, uint64(100*len(re.Sub[0].Rune)), pattern)
	}
}

func TestTemplateCacheDoesNotRetainItsInput(t *testing.T) {
	t.Parallel()

	tms, err := NewTopicMatcherStore(DefaultTopicMatcherStoreCacheSize)
	require.NoError(t, err)

	body := "topic=/books/{id}&padding=" + strings.Repeat("a", 1<<20)
	require.True(t, tms.matches([]string{"/books/1"}, deprecatedMatcher(body[6:17])))

	for k := range tms.templateCache.All() {
		assert.False(t, aliases(k, body))
	}
}
