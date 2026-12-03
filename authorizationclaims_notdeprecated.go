// Copyright (c) Kévin Dunglas <kevin@dunglas.dev>, https://mercure.rocks
// Licensed under AGPL-3.0-only with the Mercure Library Exception, see COPYRIGHT.

//go:build !deprecated_claim

package mercure

// deprecatedMercureClaims is empty without the deprecated_claim build tag: the
// bespoke mercure JWT claim is not part of the modern protocol.
type deprecatedMercureClaims struct{} //nolint:unused // embedded in claims for build-mode symmetry

func (*claims) hasLegacyClaim() bool {
	return false
}
