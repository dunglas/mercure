// Copyright (c) Kévin Dunglas <kevin@dunglas.dev>, https://mercure.rocks
// Licensed under AGPL-3.0-only with the Mercure Library Exception, see COPYRIGHT.

//go:build !deprecated_topic

package mercure

import "regexp"

// matchDeprecated is the stub compiled without the deprecated_topic
// build tag: v8 matchers are not in the binary, so nothing matches.
func (tms *TopicMatcherStore) matchDeprecated([]string, TopicMatcher, *regexp.Regexp) bool {
	return false
}

// compileDeprecated is the stub compiled without the deprecated_topic build
// tag: v8 templates are never compiled.
func (tms *TopicMatcherStore) compileDeprecated(string) (compiledMatcher, uint64, bool) {
	return compiledMatcher{}, 0, false
}

// validateDeprecated is the stub compiled without the deprecated_topic build
// tag: v8 matchers never reach validation.
func (tms *TopicMatcherStore) validateDeprecated(string) error {
	return nil
}

// templateCompileWeight is the stub compiled without the deprecated_topic build
// tag: v8 templates are never compiled.
func templateCompileWeight(string) uint64 {
	return 0
}

// deprecatedMatcherTypeCompiled is the stub compiled without the
// deprecated_topic build tag: the v8 matcher-type code is not in the binary.
func deprecatedMatcherTypeCompiled() bool {
	return false
}
