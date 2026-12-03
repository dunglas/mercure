// Copyright (c) Kévin Dunglas <kevin@dunglas.dev>, https://mercure.rocks
// Licensed under AGPL-3.0-only with the Mercure Library Exception, see COPYRIGHT.

//go:build deprecated_topic

package mercure

import (
	"errors"
	"math"
	"regexp"
	"regexp/syntax"
	"slices"
	"strings"

	"github.com/yosida95/uritemplate/v3"
)

// matchDeprecated implements the v8 matching rules: first an exact
// case-sensitive comparison, then a URI Template fallback. It powers both the
// v8 `topic=` query parameter and bare-string JWT claims when the hub is
// compiled with the deprecated_topic build tag.
// r is the regexp of the template when the caller keeps it, nil otherwise.
func (tms *TopicMatcherStore) matchDeprecated(topics []string, m TopicMatcher, r *regexp.Regexp) bool {
	if m.Type != deprecatedMatcherTypeName {
		return false
	}

	if slices.Contains(topics, m.Pattern) {
		return true
	}

	if r == nil {
		r = tms.getRegexp(m.Pattern)
	}

	if r == nil {
		return false
	}

	return tms.cachedMatch(topics, m, func(ts []string, _ string) bool {
		return slices.ContainsFunc(ts, func(t string) bool { return r.MatchString(t) && !hasDotSegment(t) })
	})
}

// hasDotSegment reports whether URL Pattern matchers, which remove dot segments, would read the topic as another path than templates do.
// It splits on every character that can start a path segment for the URL parser, including the ":" ending a scheme ("https:../x").
func hasDotSegment(topic string) bool {
	// The URL parser's input cleanup.
	topic = strings.TrimFunc(topic, func(r rune) bool { return r <= ' ' })
	topic = strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' || r == '\r' {
			return -1
		}

		return r
	}, topic)

	path, _, _ := strings.Cut(topic[schemePrefixLen(topic):], "?")
	path, _, _ = strings.Cut(path, "#")

	for segment := range strings.FieldsFuncSeq(path, func(r rune) bool { return r == '/' || r == '\\' }) {
		switch decodeUnreservedPercentEncoding(segment) {
		case ".", "..":
			return true
		}
	}

	return false
}

// deprecatedMatcherTypeCompiled reports whether the v8 matcher-type code
// (exact-or-URI-Template semantics) is compiled into this binary. Used to
// decide whether a bare-string JWT claim can resolve to the deprecated
// matcher type, independent of whether alternate topics are granted.
func deprecatedMatcherTypeCompiled() bool {
	return true
}

var errURITemplateTooComplex = errors.New("URI template too complex to compile")

// Upper bounds of templateWeight, calibrated with runtime.MemStats like the URL Pattern weights.
const (
	uriTemplateOverhead    = 2 << 10
	uriTemplateByteWeight  = 128
	uriTemplateGroupWeight = 3 << 10 // One rune-class subexpression of the generated regexp.
	regexpInstWeight       = 64
	regexpRuneWeight       = 16
)

func regexpWeight(re *syntax.Regexp) uint64 {
	insts, runes := regexpSize(re)

	return insts*regexpInstWeight + runes*regexpRuneWeight
}

// One-pass regexps copy rune tables for repeated instructions.
func regexpSize(re *syntax.Regexp) (insts, runes uint64) {
	runes = uint64(len(re.Rune))

	var sub uint64

	for _, s := range re.Sub {
		i, r := regexpSize(s)
		sub += i
		runes += r
	}

	switch {
	case re.Op == syntax.OpLiteral:
		insts = uint64(len(re.Rune))
	case re.Op == syntax.OpRepeat && re.Max >= 0:
		insts = uint64(re.Max) * (sub + 1)
		runes *= uint64(re.Max)
	case re.Op == syntax.OpRepeat && re.Min > 0:
		insts = 1 + uint64(re.Min)*sub
		runes *= uint64(re.Min)
	default:
		insts = 2 + sub + uint64(len(re.Sub))
	}

	return max(1, insts), runes
}

// templateCompileWeight is zero for selectors that compare exactly and are never compiled.
func templateCompileWeight(pattern string) uint64 {
	if !strings.Contains(pattern, "{") {
		return 0
	}

	weight := uriTemplateWeight(pattern)

	// Over the cap it is never compiled either way, so skip the parse.
	if weight > maxURLPatternWeight {
		return weight
	}

	if _, err := uritemplate.New(pattern); err != nil {
		return 0
	}

	return weight
}

// uriTemplateWeight estimates the compiled regexp of a valid template without compiling it.
func uriTemplateWeight(pattern string) uint64 {
	weight := uriTemplateOverhead + uint64(len(pattern))*uriTemplateByteWeight

	var vars uint64

	explode := false

	for i := range len(pattern) {
		switch pattern[i] {
		case '{':
			vars, explode = 1, false
		case ',':
			vars++
		case '*':
			explode = true
		case '}':
			// An exploded list repeats one group with "*"; otherwise "{0,vars-1}" copies it once per extra variable.
			if explode {
				vars = 2
			}

			weight += vars * uriTemplateGroupWeight
		}
	}

	return weight
}

// validateDeprecated refuses a v8 URI template whose regexp cannot be compiled.
// Selectors that are not valid URI templates fall back to exact comparison.
func (tms *TopicMatcherStore) validateDeprecated(pattern string) error {
	if !strings.Contains(pattern, "{") {
		return nil
	}

	if _, err := uritemplate.New(pattern); err == nil && tms.getRegexp(pattern) == nil {
		return errURITemplateTooComplex
	}

	return nil
}

// compileDeprecated returns the regexp of a v8 template selector and its estimated weight.
func (tms *TopicMatcherStore) compileDeprecated(pattern string) (compiledMatcher, uint64, bool) {
	r := tms.getRegexp(pattern)
	if r == nil {
		return compiledMatcher{}, 0, false
	}

	return compiledMatcher{template: r}, uriTemplateWeight(pattern), true
}

// getRegexp retrieves the regexp for this v8 template selector.
func (tms *TopicMatcherStore) getRegexp(pattern string) *regexp.Regexp {
	// If it's definitely not a URI template, skip to save some resources
	if !strings.Contains(pattern, "{") {
		return nil
	}

	if tms.templateCache != nil {
		if r, found := tms.templateCache.GetIfPresent(pattern); found {
			return r.value
		}
	}

	// If an error occurs, it's a raw string
	if tpl, err := uritemplate.New(pattern); err == nil {
		var r *regexp.Regexp

		if uriTemplateWeight(pattern) <= maxURLPatternWeight {
			// Use template.Regexp() instead of template.Match() for performance
			// See https://github.com/yosida95/uritemplate/pull/7
			r = templateRegexp(tpl)
		}

		if tms.templateCache != nil {
			cacheCompiled(tms.templateCache, tms.compiledCacheWeight, pattern, r, uint64(len(pattern))+templateWeight(r))
		}

		return r
	}

	return nil
}

func templateWeight(r *regexp.Regexp) uint64 {
	const overhead = 1 << 10

	if r == nil {
		return overhead
	}

	re, err := syntax.Parse(r.String(), syntax.Perl)
	if err != nil {
		return math.MaxUint32
	}

	return overhead + regexpWeight(re)
}

// templateRegexp recovers from uritemplate compiling a regexp past Go's repeat limit, which a subscriber-chosen selector can reach.
func templateRegexp(tpl *uritemplate.Template) (r *regexp.Regexp) {
	defer func() {
		if recover() != nil {
			r = nil
		}
	}()

	return tpl.Regexp()
}
