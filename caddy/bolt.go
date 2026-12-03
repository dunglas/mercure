// Copyright (c) Kévin Dunglas <kevin@dunglas.dev>, https://mercure.rocks
// Licensed under AGPL-3.0-only with the Mercure Library Exception, see COPYRIGHT.

package caddy

import (
	"bytes"
	"encoding/gob"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/caddyconfig/caddyfile"
	"github.com/dunglas/mercure"
	bolterrors "go.etcd.io/bbolt/errors"
)

func init() { //nolint:gochecknoinits
	caddy.RegisterModule(&Bolt{})
}

type Bolt struct {
	Path             string   `json:"path,omitempty"`
	BucketName       string   `json:"bucket_name,omitempty"`
	Size             *uint64  `json:"size,omitempty"`
	CleanupFrequency *float64 `json:"cleanup_frequency,omitempty"`

	transport    *mercure.BoltTransport
	transportKey string
}

// CaddyModule returns the Caddy module information.
func (*Bolt) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "http.handlers.mercure.bolt",
		New: func() caddy.Module { return new(Bolt) },
	}
}

func (b *Bolt) GetTransport() mercure.Transport { //nolint:ireturn
	return b.transport
}

// Provision provisions b's configuration.
//
//nolint:wrapcheck
func (b *Bolt) Provision(ctx caddy.Context) error {
	if b.Path == "" {
		b.Path = filepath.Join(caddy.AppDataDir(), "mercure.db")
	}

	// Set before encoding the transport key: gob encodes a nil pointer and a pointer to 0 alike.
	if b.Size == nil {
		s := uint64(mercure.BoltDefaultSize)
		b.Size = &s
	}

	var key bytes.Buffer
	if err := gob.NewEncoder(&key).Encode(b); err != nil {
		return err
	}

	key.WriteString(hubName(ctx))

	b.transportKey = key.String()

	destructor, _, err := TransportUsagePool.LoadOrNew(b.transportKey, func() (caddy.Destructor, error) {
		t, err := mercure.NewBoltTransport(
			mercure.NewSubscriberList(ctx.Value(SubscriberListCacheSizeContextKey).(int)),
			ctx.Slogger(),
			b.Path,
			b.BucketName,
			*b.Size,
			b.cleanupFrequency(),
		)
		if errors.Is(err, bolterrors.ErrTimeout) {
			return nil, fmt.Errorf("%q is already open, give each hub its own path: %w", b.Path, err)
		}

		if err != nil {
			return nil, err
		}

		return TransportDestructor[*mercure.BoltTransport]{Transport: t}, nil
	})
	if err != nil {
		return err
	}

	b.transport = destructor.(TransportDestructor[*mercure.BoltTransport]).Transport

	return nil
}

//nolint:wrapcheck
func (b *Bolt) Cleanup() error {
	_, err := TransportUsagePool.Delete(b.transportKey)

	return err
}

// UnmarshalCaddyfile sets up the handler from Caddyfile tokens.
//
//nolint:wrapcheck
func (b *Bolt) UnmarshalCaddyfile(d *caddyfile.Dispenser) error {
	for d.Next() {
		for d.NextBlock(0) {
			switch d.Val() {
			case "path":
				if !d.NextArg() {
					return d.ArgErr()
				}

				b.Path = d.Val()

			case "bucket_name":
				if !d.NextArg() {
					return d.ArgErr()
				}

				b.BucketName = d.Val()

			case "cleanup_frequency":
				if !d.NextArg() {
					return d.ArgErr()
				}

				f, e := strconv.ParseFloat(d.Val(), 64)
				if e != nil {
					return d.WrapErr(e)
				}

				b.CleanupFrequency = &f

			case "size":
				if !d.NextArg() {
					return d.ArgErr()
				}

				s, e := strconv.ParseUint(d.Val(), 10, 64)
				if e != nil {
					return d.WrapErr(e)
				}

				b.Size = &s
			}
		}
	}

	return nil
}

func (b *Bolt) cleanupFrequency() float64 {
	if b.CleanupFrequency == nil {
		return mercure.BoltDefaultCleanupFrequency
	}

	return *b.CleanupFrequency
}

var (
	_ caddy.Provisioner     = (*Bolt)(nil)
	_ caddy.CleanerUpper    = (*Bolt)(nil)
	_ caddyfile.Unmarshaler = (*Bolt)(nil)
)
