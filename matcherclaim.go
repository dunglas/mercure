// Copyright (c) Kévin Dunglas <kevin@dunglas.dev>, https://mercure.rocks
// Licensed under AGPL-3.0-only with the Mercure Library Exception, see COPYRIGHT.

//go:build deprecated_claim

package mercure

import (
	"bytes"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
)

// errStringClaimRequiresCompat is returned when a JWT mercure.publish /
// mercure.subscribe claim uses the deprecated string form in modern mode. The
// protocol requires the object form; the string form is accepted only under
// WithProtocolVersionCompatibility. Mapped to 401 on the wire.
var errStringClaimRequiresCompat = errors.New("string-form matcher claims require backward-compatibility mode")

// errMissingMatchProperty is returned when an object-form matcher claim omits
// the required "match" property (or is JSON null). The protocol requires every
// topic matcher object to carry a "match" property; a token containing such an
// entry must be rejected rather than silently treated as an empty pattern.
var errMissingMatchProperty = errors.New(`topic matcher object is missing the required "match" property`)

// matcherClaim represents a single entry in the mercure.publish or
// mercure.subscribe JWT claim. It supports both the deprecated string format
// and the object format.
type matcherClaim struct {
	TopicMatcher

	Payload any // Per-subscription payload, nil if not set
}

// MarshalJSON serialises a claim back to the wire format: a plain string for
// deprecated/unresolved entries, an object otherwise. Used when a hub signs
// its own JWTs in tests.
func (mc *matcherClaim) MarshalJSON() ([]byte, error) {
	if mc.Type == "" || mc.Type == deprecatedMatcherTypeName {
		b, err := json.Marshal(mc.Pattern)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal matcher claim pattern: %w", err)
		}

		return b, nil
	}

	obj := struct {
		Match     string      `json:"match"`
		MatchType MatcherType `json:"match_type,omitempty"`
		Payload   any         `json:"payload,omitempty"`
	}{mc.Pattern, mc.Type, mc.Payload}

	b, err := json.Marshal(obj)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal matcher claim object: %w", err)
	}

	return b, nil
}

// UnmarshalJSON handles both string and object formats in JWT claims.
// String: v8 form, accepted only in backward-compatibility mode.
// Object: {"match": "pattern", "match_type": "exact", "payload": {...}};
// match_type is case-sensitive and defaults to Exact.
//
// Always resets every field of the receiver before populating it, so reusing
// a matcherClaim across decode calls does not leak the previous Type/Payload.
//
// Decoding uses encoding/json/v2, which rejects duplicate object members and
// invalid UTF-8 rather than resolving an ambiguous claim to one reading.
func (mc *matcherClaim) UnmarshalJSON(data []byte) error {
	*mc = matcherClaim{}

	// A null entry is neither a v8 string selector nor a valid matcher object;
	// decoding null into a struct zeroes it rather than failing, so reject it
	// explicitly rather than accept an empty-pattern matcher.
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return errMissingMatchProperty
	}

	var s string
	if err := jsonv2.Unmarshal(data, &s); err == nil {
		// Empty Type signals "unresolved string claim"; resolveMatcherClaims
		// decides what it means based on the protocol version.
		mc.Pattern = s

		return nil
	}

	// Match is a pointer so an absent property is distinguishable from an
	// explicit empty string: the protocol requires the property to be present.
	var obj struct {
		Match     *string     `json:"match"`
		MatchType MatcherType `json:"match_type"`
		Payload   any         `json:"payload"`
	}

	if err := jsonv2.Unmarshal(data, &obj); err != nil {
		return err //nolint:wrapcheck
	}

	if obj.Match == nil {
		return errMissingMatchProperty
	}

	mc.Pattern = *obj.Match
	mc.Payload = obj.Payload
	mc.Type = obj.MatchType

	if mc.Type == "" {
		mc.Type = MatcherTypeExact
	}

	return nil
}

// resolveMatcherClaims validates the matcher type and pattern of each claim.
//
// String-form entries (Type == "") are only permitted under deprecated mode,
// where they map to the v8 "exact OR URI Template" rule. In modern mode the
// protocol requires the object form; silently reinterpreting bare strings as
// Exact would change the meaning of tokens minted for v8.
//
// JWT claims are untrusted until the signature is checked and stay
// attacker-shaped afterwards, so the same maxPatternLength cap and
// control-character rejection the query parser enforces also apply here (the
// entry count is already capped by validateJWT).
func resolveMatcherClaims(tms *TopicMatcherStore, claims []matcherClaim, deprecated bool) error {
	// A subscriber matches its granted URL Patterns against every update, as it does its subscribed ones.
	var urlPatternBytes int

	for i := range claims {
		if err := validateMatcherValue(claims[i].Pattern); err != nil {
			return err
		}

		switch claims[i].Type {
		case "":
			if !deprecated {
				return errStringClaimRequiresCompat
			}
		case deprecatedMatcherTypeName:
			// Only reachable through a forged object-form claim or a re-run
			// of an already-resolved string claim; reject it in modern mode.
			if !deprecated {
				return errStringClaimRequiresCompat
			}
		case MatcherTypeExact:
		case MatcherTypeURLPattern:
			if urlPatternBytes += len(claims[i].Pattern); urlPatternBytes > maxRequestURLPatternBytes {
				return errMatcherBudgetExceeded
			}
		default:
			return ErrUnsupportedMatcherType
		}
	}

	for i := range claims {
		switch claims[i].Type {
		case "":
			claims[i].Type = deprecatedMatcherTypeName
		case MatcherTypeExact, MatcherTypeURLPattern:
			if err := tms.validatePattern(claims[i].TopicMatcher); err != nil {
				return fmt.Errorf("invalid matcher in JWT claim: %w", err)
			}
		case deprecatedMatcherTypeName:
		}
	}

	return nil
}
