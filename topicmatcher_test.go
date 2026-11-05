package mercure

import (
	"regexp/syntax"
	"strconv"
	"strings"
	"testing"
	"unsafe"

	"github.com/maypok86/otter/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func exactMatcher(pattern string) TopicMatcher {
	return TopicMatcher{Type: MatcherTypeExact, Pattern: pattern}
}

func urlPatternMatcher(pattern string) TopicMatcher {
	return TopicMatcher{Type: MatcherTypeURLPattern, Pattern: pattern}
}

func TestMatchExact(t *testing.T) {
	t.Parallel()

	tms, err := NewTopicMatcherStore(DefaultTopicMatcherStoreCacheSize)
	require.NoError(t, err)

	assert.True(t, tms.matches([]string{"foo"}, exactMatcher("foo")))
	assert.False(t, tms.matches([]string{"foo"}, exactMatcher("bar")))
	assert.False(t, tms.matches([]string{"foo"}, exactMatcher("FOO")))
	assert.True(t, tms.matches([]string{"bar", "foo"}, exactMatcher("foo")))

	// The reserved wildcard always matches.
	assert.True(t, tms.matches([]string{"https://example.com/foo/bar"}, exactMatcher("*")))

	// Exact patterns are never interpreted as templates.
	assert.False(t, tms.matches([]string{"https://example.com/foo/bar"}, exactMatcher("https://example.com/{foo}/bar")))
}

func TestMatchURLPattern(t *testing.T) {
	t.Parallel()

	tms, err := NewTopicMatcherStore(DefaultTopicMatcherStoreCacheSize)
	require.NoError(t, err)

	// Named group matching
	assert.True(t, tms.matches([]string{"https://example.com/books/123"}, urlPatternMatcher("https://example.com/books/:id")))
	assert.False(t, tms.matches([]string{"https://example.com/authors/123"}, urlPatternMatcher("https://example.com/books/:id")))

	// Wildcard path
	assert.True(t, tms.matches([]string{"https://example.com/a/b/c"}, urlPatternMatcher("https://example.com/*")))

	// Multiple named groups
	assert.True(t, tms.matches([]string{"https://example.com/users/42/posts/99"}, urlPatternMatcher("https://example.com/users/:uid/posts/:pid")))
	assert.False(t, tms.matches([]string{"https://example.com/users/42"}, urlPatternMatcher("https://example.com/users/:uid/posts/:pid")))

	// Multiple topics — at least one matches
	assert.True(t, tms.matches([]string{"https://example.com/authors/123", "https://example.com/books/123"}, urlPatternMatcher("https://example.com/books/:id")))

	// Case sensitivity: paths are case-sensitive, hosts are not (RFC 3986).
	assert.False(t, tms.matches([]string{"https://example.com/BOOKS/123"}, urlPatternMatcher("https://example.com/books/:id")))
	assert.True(t, tms.matches([]string{"https://EXAMPLE.com/books/123"}, urlPatternMatcher("https://example.com/books/:id")))

	// Match results are cached with a struct key (no collision possible). The
	// key is scoped to the base URL patterns were resolved against.
	_, found := tms.matchCache.GetIfPresent(matchCacheKey{
		Base:    tms.base(),
		Type:    MatcherTypeURLPattern,
		Pattern: "https://example.com/books/:id",
		Topics:  "https://example.com/books/123",
	})
	assert.True(t, found)
}

// TestMatchURLPatternRelative covers the spec case where both pattern and
// topic are relative — the shape the hub uses when it dispatches subscription
// events on `/.well-known/mercure/subscriptions/{match_type}/{match}/{subscriber}`
// topics. Relative ↔ relative must match; relative ↔ absolute must not.
func TestMatchURLPatternRelative(t *testing.T) {
	t.Parallel()

	tms, err := NewTopicMatcherStore(0)
	require.NoError(t, err)

	assert.True(t, tms.matches(
		[]string{"/.well-known/mercure/subscriptions/exact/foo/bar"},
		urlPatternMatcher("/.well-known/mercure/subscriptions/exact/:match/:subscriber"),
	))
	assert.True(t, tms.matches([]string{"/books/123"}, urlPatternMatcher("/books/:id")))
	assert.False(t, tms.matches([]string{"/authors/123"}, urlPatternMatcher("/books/:id")))

	// A relative pattern is anchored at the hub origin: an absolute topic on
	// a different origin must not match, and vice versa.
	assert.False(t, tms.matches([]string{"https://example.com/books/123"}, urlPatternMatcher("/books/:id")))
	assert.False(t, tms.matches([]string{"/books/123"}, urlPatternMatcher("https://example.com/books/:id")))
}

// TestMatchURLPatternConfiguredBase exercises the case the synthetic fallback
// cannot handle: a relative pattern matches an absolute topic on the hub URL
// (and vice-versa) when the store is configured with the real hub URL as base.
func TestMatchURLPatternConfiguredBase(t *testing.T) {
	t.Parallel()

	tms, err := NewTopicMatcherStore(0)
	require.NoError(t, err)
	require.NoError(t, tms.setBaseURL("https://hub.example.com"))

	assert.True(t, tms.matches([]string{"https://hub.example.com/books/123"}, urlPatternMatcher("/books/:id")))
	assert.True(t, tms.matches([]string{"/books/123"}, urlPatternMatcher("https://hub.example.com/books/:id")))
	assert.False(t, tms.matches([]string{"https://other.example.com/books/123"}, urlPatternMatcher("/books/:id")))
}

func TestValidatePattern(t *testing.T) {
	t.Parallel()

	tms, err := NewTopicMatcherStore(0)
	require.NoError(t, err)

	// Any string is a valid exact pattern.
	assert.NoError(t, tms.validatePattern(exactMatcher("{unclosed")))

	// Both absolute and relative URL patterns are accepted (relative ones
	// are anchored at the hub URL per the spec).
	assert.NoError(t, tms.validatePattern(urlPatternMatcher("https://example.com/books/:id")))
	assert.NoError(t, tms.validatePattern(urlPatternMatcher("*://example.com/books/:id")))
	assert.NoError(t, tms.validatePattern(urlPatternMatcher("/books/:id")))

	// Genuinely malformed patterns still fail.
	require.Error(t, tms.validatePattern(urlPatternMatcher("{unclosed")))

	// Unknown matcher types are rejected.
	assert.ErrorIs(t, tms.validatePattern(TopicMatcher{Type: "Regexp", Pattern: "fo+"}), ErrUnsupportedMatcherType)
}

func TestMatchCacheBoundedByWeight(t *testing.T) {
	t.Parallel()

	tms, err := NewTopicMatcherStore(100)
	require.NoError(t, err)

	big := strings.Repeat("a", 64*1024)
	for i := range 100 {
		tms.matches(
			[]string{"https://example.com/" + strconv.Itoa(i) + "/" + big, "https://example.com/other"},
			TopicMatcher{Type: MatcherTypeURLPattern, Pattern: "https://example.com/*"},
		)
	}

	var weight, heaviest int

	tms.matchCache.All()(func(k matchCacheKey, v bool) bool {
		w := int(matchCacheEntryWeight(k, v))
		weight += w
		heaviest = max(heaviest, w)

		return true
	})

	// Allow one oversized entry beyond the approximate cache budget.
	assert.LessOrEqual(t, weight, 100*avgMatchCacheEntrySize+heaviest)
}

func compiledCacheWeight[T any](c *otter.Cache[string, compiled[T]]) uint64 {
	c.CleanUp()

	var weight uint64

	for _, v := range c.All() {
		weight += uint64(v.weight)
	}

	return weight
}

func TestURLPatternCacheBoundedByWeight(t *testing.T) {
	t.Parallel()

	tms, err := NewTopicMatcherStore(10_000)
	require.NoError(t, err)

	for i := range 20 {
		pattern := "/" + strconv.Itoa(i) + strings.Repeat("/(a|b)*", 146)
		require.NoError(t, tms.validatePattern(urlPatternMatcher(pattern)))
	}

	// Counting entries would have retained all 20, some 2.6 MB under a 1 MB budget.
	assert.Less(t, tms.urlPatterns.EstimatedSize(), 20)
	assert.LessOrEqual(t, compiledCacheWeight(tms.urlPatterns), tms.compiledCacheWeight)
}

func TestURLPatternHeavierThanCacheIsNotCached(t *testing.T) {
	t.Parallel()

	tms, err := NewTopicMatcherStore(100)
	require.NoError(t, err)

	assert.True(t, tms.matches([]string{"/books/1"}, urlPatternMatcher("/books/:id")))
	assert.Zero(t, tms.urlPatterns.EstimatedSize())
}

// aliases reports whether s shares its backing array with buf.
func aliases(s, buf string) bool {
	p, start := uintptr(unsafe.Pointer(unsafe.StringData(s))), uintptr(unsafe.Pointer(unsafe.StringData(buf)))

	return len(s) > 0 && p >= start && p < start+uintptr(len(buf))
}

func TestCachesDoNotRetainTheirInput(t *testing.T) {
	t.Parallel()

	tms, err := NewTopicMatcherStore(DefaultTopicMatcherStoreCacheSize)
	require.NoError(t, err)

	// Like url.ParseQuery, unescaped names and values are slices of the whole body.
	body := "match_urlpattern=/books/:id&topic=/books/1&padding=" + strings.Repeat("a", 1<<20)
	m := TopicMatcher{Type: MatcherType(body[6:16]), Pattern: body[17:27]}
	topic := body[34:42]

	require.Equal(t, urlPatternMatcher("/books/:id"), m)
	require.Equal(t, "/books/1", topic)

	require.True(t, tms.matches([]string{topic}, m))
	require.Equal(t, 1, tms.matchCache.EstimatedSize())

	for k := range tms.matchCache.All() {
		assert.False(t, aliases(string(k.Type), body))
		assert.False(t, aliases(k.Pattern, body))
		assert.False(t, aliases(k.Topics, body))
	}

	p, err := tms.getOrCompileURLPattern(m.Pattern)
	require.NoError(t, err)

	for name := range p.Exec("/books/1", tms.base()).Pathname.Groups {
		assert.False(t, aliases(name, body), "group name %q", name)
	}
}

func TestURLPatternWeightExpandsRepetitions(t *testing.T) {
	t.Parallel()

	assert.Greater(t, urlPatternWeight("/(a{1000})"), uint64(1000*regexpInstWeight))
	assert.Greater(t, urlPatternWeight(`/(\pL)`), urlPatternWeight("/(a)"))
}

func TestURLPatternRegexpGroups(t *testing.T) {
	t.Parallel()

	assert.Equal(t, []string{"a|b", `c(?:d\))`}, urlPatternRegexpGroups(`/\(x/(a|b)/:id(c(?:d\)))`))
	assert.Empty(t, urlPatternRegexpGroups("/books/:id/*"))
}

func TestURLPatternTooComplexRejectedBeforeCompiling(t *testing.T) {
	t.Parallel()

	tms, err := NewTopicMatcherStore(DefaultTopicMatcherStoreCacheSize)
	require.NoError(t, err)

	_, err = tms.getOrCompileURLPattern("https://example.com/" + strings.Repeat("(a{1000})", 400))
	require.ErrorIs(t, err, errURLPatternTooComplex)

	_, err = tms.getOrCompileURLPattern("https://example.com/" + strings.Repeat("a", maxTopicLength-20))
	require.NoError(t, err, "a plain pattern of the maximum topic length stays valid")
}

func TestRegexpWeightCountsRepeatedRuneTables(t *testing.T) {
	t.Parallel()

	for _, pattern := range []string{`\pL{100}`, `\pL{100,}`} {
		re, err := syntax.Parse(pattern, syntax.Perl)
		require.NoError(t, err)

		_, runes := regexpSize(re)
		assert.GreaterOrEqual(t, runes, uint64(100*len(re.Sub[0].Rune)), pattern)
	}

	assert.Greater(t, urlPatternWeight(`/(\pL{100})`), uint64(maxURLPatternWeight))
}
