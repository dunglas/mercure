// Copyright (c) Kévin Dunglas <kevin@dunglas.dev>, https://mercure.rocks
// Licensed under AGPL-3.0-only with the Mercure Library Exception, see COPYRIGHT.

package mercure

// testUpdate builds an update from a canonical-plus-alternates topic list.
func testUpdate(u *Update, topics ...string) *Update {
	u.Topics = topics

	return u
}
