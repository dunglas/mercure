// Copyright (c) Kévin Dunglas <kevin@dunglas.dev>, https://mercure.rocks
// Licensed under AGPL-3.0-only with the Mercure Library Exception, see COPYRIGHT.

//go:build deprecated_topic

package mercure

// resolveDeprecatedStringClaim is not needed in deprecated builds: the
// resolution happens in resolveMatcherClaims directly. This file hosts the
// deprecated halves of the matcher parsing helpers instead.

// appendDeprecatedTopicMatchers wraps each value of the v8 `topic` query
// parameter into a deprecated TopicMatcher (exact or URI Template matching).
// Only called when the hub runs under WithProtocolVersionCompatibility. It
// delegates to appendMatchers, which keeps the v8 "exact or URI Template"
// fallback and only refuses templates too complex to compile.
func (h *Hub) appendDeprecatedTopicMatchers(matchers []TopicMatcher, values []string) ([]TopicMatcher, error) {
	return h.appendMatchers(matchers, deprecatedMatcherTypeName, values)
}
