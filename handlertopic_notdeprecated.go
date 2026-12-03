// Copyright (c) Kévin Dunglas <kevin@dunglas.dev>, https://mercure.rocks
// Licensed under AGPL-3.0-only with the Mercure Library Exception, see COPYRIGHT.

//go:build !deprecated_topic

package mercure

import "net/http"

// registerDeprecatedSubscriptionHandlers is the stub compiled without the
// deprecated_topic build tag: the v8 subscription routes are not in the
// binary.
func (h *Hub) registerDeprecatedSubscriptionHandlers(*http.ServeMux) bool {
	return false
}
