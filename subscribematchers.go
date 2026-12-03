// Copyright (c) Kévin Dunglas <kevin@dunglas.dev>, https://mercure.rocks
// Licensed under AGPL-3.0-only with the Mercure Library Exception, see COPYRIGHT.

package mercure

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
)

const (
	maxMatcherCount  = 100
	maxPatternLength = 4096
	// Known matcher parameter names are a few bytes long.
	maxMatcherParamLength = 64
	// Bound total pattern compilation work before compiling any pattern.
	maxRequestPatternWeight = 4 * maxURLPatternWeight
	// Matching costs at most about 12 µs per URL Pattern byte per KiB of topic,
	// so about 100 ms for the 8 KiB of patterns a request or a token may carry.
	maxRequestURLPatternBytes = 8 << 10
	// Bound the topics of the subscription events of one request: enough for
	// any single matcher, and for maxMatcherCount matchers of ordinary length.
	maxSubscriptionEventsMatchersLength = 4 * maxTopicLength

	// paramMatch is both the subscribe query parameter selecting the Exact
	// matcher type and the mux path-variable name for the subscription API
	// URLs. A "match_<matcher_type>" query parameter (e.g. "match_urlpattern")
	// selects that matcher type; bare "match" defaults to Exact, mirroring the
	// optional match_type of authorization details.
	paramMatch = "match"
	// paramMatchType is the mux path-variable name for the matcher type in the
	// subscription API URLs.
	paramMatchType = "match_type"

	// paramTopic is the deprecated v8 subscribe query parameter (exact or URI
	// Template), honored only under WithProtocolVersionCompatibility(8) and the
	// deprecated_topic build tag. It is also the path-variable name of the
	// deprecated /subscriptions/{topic} routes.
	paramTopic = "topic"
)

var (
	errMissingMatcher = errors.New(`missing "match" subscription parameter`)
	// errUnknownMatcherParam is returned for query parameters in the reserved
	// "match" namespace that are not defined by the protocol (an unknown
	// matcher type or a case typo); parameter names are case-sensitive and the
	// request must be rejected per the spec.
	errUnknownMatcherParam   = errors.New("unknown topic matcher query parameter")
	errMixedProtocolParams   = errors.New("0.x and 1.x subscribe query parameters cannot be mixed")
	errInvalidMatcherValue   = errors.New("topic matcher values must be valid UTF-8 without control characters")
	errTooManyMatchers       = fmt.Errorf("too many matchers (max %d)", maxMatcherCount)
	errPatternTooLong        = fmt.Errorf("pattern too long (max %d bytes)", maxPatternLength)
	errMatcherBudgetExceeded = errors.New("topic matcher compilation budget exceeded")
	// errInvalidMatcherPattern wraps a pattern-compilation failure. The
	// underlying compiler error is kept in the chain for logging but must never
	// be written to the client: for some malformed URL Patterns go-urlpattern
	// returns a struct dump embedding a live heap pointer (CWE-209).
	errInvalidMatcherPattern = errors.New("invalid topic matcher pattern")

	errSubscriptionEventsTooLong = fmt.Errorf("percent-encoded matchers too long for subscription events (max %d bytes in total)", maxSubscriptionEventsMatchersLength)
)

// parseMatchers extracts topic matchers from the subscribe query parameters:
//   - "match" → Exact matching (the default matcher type)
//   - "match_<matcher_type>" (e.g. "match_urlpattern") → that matcher type
//   - "topic" → the deprecated v8 parameter (exact or URI Template), honored
//     only in compatibility mode; see appendDeprecatedTopicMatchers.
//
// Any other parameter in the reserved "match" namespace (an unknown matcher
// type or a case typo of a known one) is rejected with an error mapped to a
// 400 status code. Parameter names are case-sensitive.
func (h *Hub) parseMatchers(query url.Values, deprecated bool) ([]TopicMatcher, error) {
	if deprecated && h.isLegacyClient(query) && hasModernMatcher(query) {
		return nil, errMixedProtocolParams
	}

	if err := h.checkCompileBudget(query, deprecated); err != nil {
		return nil, err
	}

	var matchers []TopicMatcher

	// Iterate parameter names in sorted order so the resulting matcher order —
	// observable in subscription IDs, the subscription API listing and span
	// attributes — is deterministic, independent of Go's map iteration order.
	for _, key := range slices.Sorted(maps.Keys(query)) {
		values := query[key]
		if key == paramTopic {
			if !deprecated {
				return nil, fmt.Errorf("%w: %q (use %q or %q)", errUnknownMatcherParam, key, paramMatch, paramMatch+"_"+string(MatcherTypeURLPattern))
			}

			m, err := h.appendDeprecatedTopicMatchers(matchers, values)
			if err != nil {
				return nil, err
			}

			matchers = m

			continue
		}

		matcherType, ok := matcherTypeFromParam(key)
		if !ok {
			// Reject anything in the reserved "match" namespace that is not a
			// valid matcher parameter (an unknown matcher type or a case typo
			// of a known name) instead of silently ignoring it. The prefix
			// check is case-insensitive to catch typos of the case-sensitive
			// names.
			if len(key) >= len(paramMatch) && strings.EqualFold(key[:len(paramMatch)], paramMatch) {
				return nil, quotedError(key, maxMatcherParamLength, errUnknownMatcherParam)
			}

			continue
		}

		m, err := h.appendMatchers(matchers, matcherType, values)
		if err != nil {
			return nil, err
		}

		matchers = m
	}

	if len(matchers) == 0 {
		return nil, errMissingMatcher
	}

	if h.subscriptions {
		if err := checkSubscriptionEventsBudget(matchers); err != nil {
			return nil, err
		}
	}

	return matchers, nil
}

// checkSubscriptionEventsBudget bounds the topics of the subscription events a
// request causes: they embed its percent-encoded matchers, skip
// Update.Validate, miss every cache and are matched against every subscriber.
func checkSubscriptionEventsBudget(matchers []TopicMatcher) error {
	length := 0
	for _, m := range matchers {
		length += len(escapeMatcher(m))
		if length > maxSubscriptionEventsMatchersLength {
			return errSubscriptionEventsTooLong
		}
	}

	return nil
}

// hasModernMatcher reports whether the query carries a 1.x matcher parameter.
// last_event_id is left out so 0.x clients sending it beside topic keep replaying history.
func hasModernMatcher(query url.Values) bool {
	for key := range query {
		if strings.HasPrefix(key, paramMatch) {
			return true
		}
	}

	return false
}

// checkCompileBudget runs before compiling so an over-budget request compiles nothing.
func (h *Hub) checkCompileBudget(query url.Values, deprecated bool) error {
	var urlPatternBytes int

	for _, pattern := range query[paramMatch+"_"+string(MatcherTypeURLPattern)] {
		if err := validateMatcherValue(pattern); err != nil {
			return err
		}

		if urlPatternBytes += len(pattern); urlPatternBytes > maxRequestURLPatternBytes {
			return errMatcherBudgetExceeded
		}
	}

	if !deprecated {
		return nil
	}

	var total uint64

	add := func(pattern string, weight uint64) error {
		if err := validateMatcherValue(pattern); err != nil {
			return err
		}

		// validatePattern rejects a pattern above the per-entry cap without compiling it.
		if weight > maxURLPatternWeight {
			return nil
		}

		if weight > maxRequestPatternWeight-total {
			return errMatcherBudgetExceeded
		}

		total += weight

		return nil
	}

	for _, pattern := range query[paramTopic] {
		if err := add(pattern, templateCompileWeight(pattern)); err != nil {
			return err
		}
	}

	return nil
}

// matcherTypeFromParam maps a subscribe query parameter name to its matcher
// type. Bare "match" is the Exact default (mirroring the optional match_type of
// authorization details); "match_<matcher_type>" selects that type. The boolean
// is false when the name is not in the "match" namespace or names an unknown
// matcher type.
func matcherTypeFromParam(key string) (MatcherType, bool) {
	if key == paramMatch {
		return MatcherTypeExact, true
	}

	suffix, ok := strings.CutPrefix(key, paramMatch+"_")
	if !ok {
		return "", false
	}

	// Anything not in the wire-addressable set (including the internal
	// deprecated type) is rejected.
	mt := MatcherType(suffix)
	if !knownMatcherType(mt) {
		return "", false
	}

	// The key can be a slice of the request body, which the subscriber outlives.
	return MatcherType(strings.Clone(suffix)), true
}

// appendMatchers validates each value of one topic matcher query parameter
// and appends one TopicMatcher per value.
func (h *Hub) appendMatchers(matchers []TopicMatcher, matcherType MatcherType, values []string) ([]TopicMatcher, error) {
	// matcherType is already resolved (a known wire type from
	// matcherTypeFromParam, or the internal deprecated type from the
	// deprecated-topic path), so the type-membership gate is not repeated here;
	// only the per-value length, charset and pattern checks apply.
	for _, v := range values {
		if len(matchers) >= maxMatcherCount {
			return nil, errTooManyMatchers
		}

		if err := validateMatcherValue(v); err != nil {
			return nil, err
		}

		// The value can be a slice of the request body, which the subscriber outlives.
		m := TopicMatcher{Type: matcherType, Pattern: strings.Clone(v)}
		if err := h.topicMatcherStore.validatePattern(m); err != nil {
			// The compiler error can embed heap internals (CWE-209); hide it
			// behind a generic sentinel.
			return nil, fmt.Errorf("%w (%s): %w", errInvalidMatcherPattern, matcherType, err)
		}

		matchers = append(matchers, m)
	}

	return matchers, nil
}
