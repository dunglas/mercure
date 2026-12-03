// Copyright (c) Kévin Dunglas <kevin@dunglas.dev>, https://mercure.rocks
// Licensed under AGPL-3.0-only with the Mercure Library Exception, see COPYRIGHT.

package caddy

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/caddyserver/caddy/v2/caddyconfig/caddyfile"
	"github.com/dunglas/mercure"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBoltCleanupFrequency(t *testing.T) {
	t.Parallel()

	for block, want := range map[string]float64{
		"bolt {\n\tsize 5\n}":                          mercure.BoltDefaultCleanupFrequency,
		"bolt {\n\tsize 5\n\tcleanup_frequency 0\n}":   0,
		"bolt {\n\tsize 5\n\tcleanup_frequency 0.2\n}": 0.2,
	} {
		var b Bolt
		require.NoError(t, b.UnmarshalCaddyfile(caddyfile.NewTestDispenser(block)))
		assert.InDelta(t, want, b.cleanupFrequency(), 0)
	}
}

func TestBoltProvisionSize(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		json, caddyfile string
		want            uint64
	}{
		{`{}`, "bolt", mercure.BoltDefaultSize},
		{`{}`, "bolt {\n\tsize 10000\n}", mercure.BoltDefaultSize},
		{`{"size":0}`, "bolt {\n\tsize 0\n}", 0},
		{`{"size":5}`, "bolt {\n\tsize 5\n}", 5},
	} {
		fromJSON, fromCaddyfile := &Bolt{}, &Bolt{}
		require.NoError(t, json.Unmarshal([]byte(tc.json), fromJSON))
		require.NoError(t, fromCaddyfile.UnmarshalCaddyfile(caddyfile.NewTestDispenser(tc.caddyfile)))

		path := filepath.Join(t.TempDir(), "mercure.db")
		for _, b := range []*Bolt{fromJSON, fromCaddyfile} {
			b.Path = path
			require.NoError(t, b.Provision(hubContext(t, "")))
			t.Cleanup(func() { assert.NoError(t, b.Cleanup()) })
			assert.Equal(t, tc.want, *b.Size, tc.caddyfile)
		}

		assert.Same(t, fromJSON.transport, fromCaddyfile.transport, tc.caddyfile)
	}
}
