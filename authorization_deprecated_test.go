// Copyright (c) Kévin Dunglas <kevin@dunglas.dev>, https://mercure.rocks
// Licensed under AGPL-3.0-only with the Mercure Library Exception, see COPYRIGHT.

//go:build deprecated_claim

package mercure

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// wrongKey signs nothing these tests present: it only has to be non-empty, which
// ErrMissingKey now requires.
var wrongKey = []byte("!NotTheSigningKey!") //nolint:gochecknoglobals

type authorizationTestData struct {
	algorithm       string
	privateKey      string
	publicKey       string
	certificate     string
	validEmpty      string
	valid           string
	validForCert    string
	validNamespaced string
}

var authTestData = []authorizationTestData{
	{
		algorithm:       "HS256",
		privateKey:      "!ChangeMe!",
		publicKey:       "!ChangeMe!",
		certificate:     "",
		validEmpty:      "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.e30._esyynAyo2Z6PyGe0mM_SuQ3c-C7sMQJ1YxVLvlj80A",
		valid:           "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJtZXJjdXJlIjp7InB1Ymxpc2giOlsiZm9vIiwiYmFyIl0sInN1YnNjcmliZSI6WyJmb28iLCJiYXoiXX19.e7USPnr2YHHqLYSu9-jEVsynuTXGtAQUDAZuzoR8lxQ",
		validForCert:    "",
		validNamespaced: "",
	},
	{
		algorithm: "RS256",
		privateKey: `-----BEGIN RSA PRIVATE KEY-----
MIICWwIBAAKBgHVwuJsFmzsFnOkGj+OgAp4lTNqRCF0RZSmjY+ECWOJ3sSEzQ8qt
kJe61uSjr/PKmqvBxxex0YtUL7waSS4jvq3ws8BmWIxK2GqoAVjLjK8HzThSPQpg
v2AjiEXD6iAERHeySLGjYAUgfMrVJ01J5fNSL+O+bCd7nPuNAyYHCOOHAgMBAAEC
gYAiOKOCgMK4Ey2i9YeOQ70fiiz375UpUX1SAcuD8KQn8crKqt6RO7xLimU+ILiP
6LTjYcb7D5TI7dIvFNXIPSA9tpGbuPqzwa0aBkIoIxJkJ7vs6gHijq3kAQl3mik2
ddzL7OtdlbXG8fRnvgKsRLw2gVlv4+8C3OKmKADJR1bSQQJBAM/xS49IxjUIXMLO
77tsGd+VxpKo1jrUG5Ao9feFfSxWiFnnlDG9DOriDvguPf0WUkU08j7fC3A3AKVd
dQkkqWECQQCQlPSA96lJIUD9xCx7S46L7+e+A2EWnhyMb3u4D1EY5rZdA3/Zzc3P
68Jb8RtRryGuDvezLRcqmVJWq5X97i3nAkADeJ2wSKC2ZetWfSnXURileNSVwifB
V6UWJPjmJt5ODSu9hHYe1m8OxLNHRU5XmTXKXfXlQsfoGaLzH7pCatBBAkBraBzT
iiiaiTeszYV1+sVks85m3D/N+5udwFwaelZ2tz4Wjzj1ZuxUYAI9JzpyTjYpBjmB
RCgHn2sJs+Jzh/NVAkEAnRQKOSQRcm/o4PWNsvrqRwoqUzDcnVcEY67pKPwcnnlR
Ki0jUpg2xzzwyA+nEI6Bf6CDaHKnCqxL7x0yk2XqeA==
-----END RSA PRIVATE KEY-----
`,
		publicKey: `-----BEGIN PUBLIC KEY-----
MIGeMA0GCSqGSIb3DQEBAQUAA4GMADCBiAKBgHVwuJsFmzsFnOkGj+OgAp4lTNqR
CF0RZSmjY+ECWOJ3sSEzQ8qtkJe61uSjr/PKmqvBxxex0YtUL7waSS4jvq3ws8Bm
WIxK2GqoAVjLjK8HzThSPQpgv2AjiEXD6iAERHeySLGjYAUgfMrVJ01J5fNSL+O+
bCd7nPuNAyYHCOOHAgMBAAE=
-----END PUBLIC KEY-----
`,
		certificate: `-----BEGIN CERTIFICATE-----
MIIChDCCAe0CCQDlJhrdK2G+pDANBgkqhkiG9w0BAQsFADCBhTELMAkGA1UEBhMC
VVMxEzARBgNVBAgMCkNhbGlmb3JuaWExFjAUBgNVBAcMDVNhbiBGcmFuY2lzY28x
EjAQBgNVBAoMCUFjbWUsIEluYzEUMBIGA1UEAwwLZXhhbXBsZS5jb20xHzAdBgkq
hkiG9w0BCQEWEGFjbWVAZXhhbXBsZS5jb20wIBcNMjAxMjIxMTYxNjM2WhgPMzAy
MDA0MjMxNjE2MzZaMIGFMQswCQYDVQQGEwJVUzETMBEGA1UECAwKQ2FsaWZvcm5p
YTEWMBQGA1UEBwwNU2FuIEZyYW5jaXNjbzESMBAGA1UECgwJQWNtZSwgSW5jMRQw
EgYDVQQDDAtleGFtcGxlLmNvbTEfMB0GCSqGSIb3DQEJARYQYWNtZUBleGFtcGxl
LmNvbTCBnjANBgkqhkiG9w0BAQEFAAOBjAAwgYgCgYB1cLibBZs7BZzpBo/joAKe
JUzakQhdEWUpo2PhAljid7EhM0PKrZCXutbko6/zypqrwccXsdGLVC+8GkkuI76t
8LPAZliMSthqqAFYy4yvB804Uj0KYL9gI4hFw+ogBER3skixo2AFIHzK1SdNSeXz
Ui/jvmwne5z7jQMmBwjjhwIDAQABMA0GCSqGSIb3DQEBCwUAA4GBABosw/cIJkKr
KKBRFBiYuZEeilRHVP2UiUzC8dAASLyw7r63Fg8J7NEN5bYFNdNw1uvvteMryjYu
t+4Iti/mSObpG8FbNb/pOkSJjuJvAxnAIL8iM/DbF28a0SfWiluu5Nk/PciJXLU4
Utb8p35tfj97usdiEB0AN8ray4wZbVWj
-----END CERTIFICATE-----
`,
		validEmpty:      "eyJhbGciOiJSUzI1NiIsInR5cCI6IkpXVCJ9.e30.YbkSeO9GIBYedph1uSQz0Y6zp1NwDEB8O7ek3cc3Vw4Fjh6DwrJAwmXoNSqT6FhHDv14QG70qPIuyzsR0Q9nHFo7hGEqE8E85F8z3Pj5eBjHKBMJFno7jww514Vyp35c490ZHD6_d3F9PmxWrPkKezc1mcwlCegwiMJIS2CeR7k",
		valid:           "eyJhbGciOiJSUzI1NiIsInR5cCI6IkpXVCJ9.eyJtZXJjdXJlIjp7InB1Ymxpc2giOlsiZm9vIiwiYmFyIl0sInN1YnNjcmliZSI6WyJmb28iLCJiYXoiXX19.B-ZBdmCbtDaP27wB_DvF9xIetQm88M2Q1d-LP2DZoEHrz6lYDuHkgXzSDnFdbLCZ653e0r_VOaKxe2Pc6R4F0ok2vksC6P5gHhqIUcQuTSlzNFyTrg4tyy4mMkcm1h85te9gkV4LR6TABfZpFPqqIS4t7fpCMxvtAkyf_RR5Fq4",
		validForCert:    "eyJhbGciOiJSUzI1NiIsInR5cCI6IkpXVCIsImtpZCI6IkxIbzlPMmNNUzBqbzRsQWwtRk11ayJ9.eyJodHRwczovL21lcmN1cmUucm9ja3MvIjp7InB1Ymxpc2giOlsiZm9vIiwiYmFyIl0sInN1YnNjcmliZSI6WyJmb28iLCJiYXoiXX0sImlzcyI6Imh0dHBzOi8vbWVyY3VyZS10ZXN0LmV1LmF1dGgwLmNvbS8iLCJzdWIiOiJhdXRoMHw1ZmRjM2U4OGUzYjA0YjAwNzZhNTQxM2MiLCJhdWQiOlsiaHR0cHM6Ly9tZXJjdXJlLnJvY2tzL2FwaSIsImh0dHBzOi8vbWVyY3VyZS10ZXN0LmV1LmF1dGgwLmNvbS91c2VyaW5mbyJdLCJpYXQiOjE2MDgyNzAxMTQsImF6cCI6IjMwMWh6bUJBMnZ5ZzdnSlZiSEVMUlRDell0dUJrVU52Iiwic2NvcGUiOiJvcGVuaWQgcHJvZmlsZSBlbWFpbCJ9.QAZKFSYpDJ39Cln-khjyjVzKJkiSCO4o9qIzw395fuP09rPfoLYcbdEoWg_pHN6GqO6oDNr9I2RR7p0FGhZAamXVtZzSd2V8Fv-BM0TfUBeJbb0sCMaSA2Nv3izs2dk_0zoQjGFH_LSNExGkJjwKLBj059GT6o_abtr2iz_77A8",
		validNamespaced: "eyJhbGciOiJSUzI1NiIsInR5cCI6IkpXVCJ9.eyJodHRwczovL21lcmN1cmUucm9ja3MvIjp7InB1Ymxpc2giOlsiZm9vIiwiYmFyIl0sInN1YnNjcmliZSI6WyJmb28iLCJiYXoiXX19.SmTVZkxlNbzHlaF4MfA3Fp5d1W2COmHlYPgc6SodAJOQtHh1Uxz0jkhA611w0OSwCaA8C5gqUd-GgekgHVPCBkIzV0qPmmhhJpTtotkeCX3N7oBOJOi58xXouNCNt0vnUH6xACqiZJq_FhNG9ZqP5saa4xNd1E-F1E9Vo1mFji4",
	},
	{
		algorithm: "ES256",
		privateKey: `-----BEGIN EC PRIVATE KEY-----
MHcCAQEEIDZCo0gXrI9bKtspq8mLSrQ7BrGRm4WQylp4V2tx4MewoAoGCCqGSM49
AwEHoUQDQgAEOnSJ6Iht/FleVEz4s3ZFGcWQCM/IrX2Ld/0veRv8vTAm3NU/fErG
zL/raNhOxt+BcXqZ6IpQQ4aWOFZh3hDd+Q==
-----END EC PRIVATE KEY-----
`,
		publicKey: `-----BEGIN PUBLIC KEY-----
MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAEOnSJ6Iht/FleVEz4s3ZFGcWQCM/I
rX2Ld/0veRv8vTAm3NU/fErGzL/raNhOxt+BcXqZ6IpQQ4aWOFZh3hDd+Q==
-----END PUBLIC KEY-----
`,
		certificate: `-----BEGIN CERTIFICATE-----
MIICYjCCAgmgAwIBAgIUXRW9kusU+9K8dehUwIMiRYfJjC8wCgYIKoZIzj0EAwIw
gYUxCzAJBgNVBAYTAlVTMRMwEQYDVQQIDApDYWxpZm9ybmlhMRYwFAYDVQQHDA1T
YW4gRnJhbmNpc2NvMRIwEAYDVQQKDAlBY21lLCBJbmMxFDASBgNVBAMMC2V4YW1w
bGUuY29tMR8wHQYJKoZIhvcNAQkBFhBhY21lQGV4YW1wbGUuY29tMCAXDTI0MDkx
NDA3MjEzM1oYDzMwMjAwODIzMDcyMTMzWjCBhTELMAkGA1UEBhMCVVMxEzARBgNV
BAgMCkNhbGlmb3JuaWExFjAUBgNVBAcMDVNhbiBGcmFuY2lzY28xEjAQBgNVBAoM
CUFjbWUsIEluYzEUMBIGA1UEAwwLZXhhbXBsZS5jb20xHzAdBgkqhkiG9w0BCQEW
EGFjbWVAZXhhbXBsZS5jb20wWTATBgcqhkjOPQIBBggqhkjOPQMBBwNCAAQ6dIno
iG38WV5UTPizdkUZxZAIz8itfYt3/S95G/y9MCbc1T98SsbMv+to2E7G34Fxepno
ilBDhpY4VmHeEN35o1MwUTAdBgNVHQ4EFgQUfE5wC1hbiE60iRLKmevGqbeMSyww
HwYDVR0jBBgwFoAUfE5wC1hbiE60iRLKmevGqbeMSywwDwYDVR0TAQH/BAUwAwEB
/zAKBggqhkjOPQQDAgNHADBEAiB84zB7sZrNN8KzDO1JgeS8h2mtUeceAqnCnBwZ
krdhhAIgQg4ytVMOy0m51tnOJ+B9nq9keVwNlsJOf7rwGVpRlFQ=
-----END CERTIFICATE-----
`,
		validEmpty:      "eyJhbGciOiJFUzI1NiIsInR5cCI6IkpXVCJ9.e30.hINnU7MroT7vlOH_DHCesipKULonewy_jnc7pNBrqCD-C9I-FjFOK8dBwbb1zG9nppYvvMDt5filtIwvcVDZUw",
		valid:           "eyJhbGciOiJFUzI1NiIsInR5cCI6IkpXVCJ9.eyJtZXJjdXJlIjp7InB1Ymxpc2giOlsiZm9vIiwiYmFyIl0sInN1YnNjcmliZSI6WyJmb28iLCJiYXoiXX19.5iVzGj4lm-MxaqKGOcBUdu3nAajsH1H0nq2mTyOdc9dvEyRqkKWShK-cK6KC5rkKv7vWNt8gRjR4-aV5ckvRzA",
		validForCert:    "eyJhbGciOiJFUzI1NiIsInR5cCI6IkpXVCJ9.eyJodHRwczovL21lcmN1cmUucm9ja3MvIjp7InB1Ymxpc2giOlsiZm9vIiwiYmFyIl0sInN1YnNjcmliZSI6WyJmb28iLCJiYXoiXX0sImlzcyI6Imh0dHBzOi8vbWVyY3VyZS10ZXN0LmV1LmF1dGgwLmNvbS8iLCJzdWIiOiJhdXRoMHw1ZmRjM2U4OGUzYjA0YjAwNzZhNTQxM2MiLCJhdWQiOlsiaHR0cHM6Ly9tZXJjdXJlLnJvY2tzL2FwaSIsImh0dHBzOi8vbWVyY3VyZS10ZXN0LmV1LmF1dGgwLmNvbS91c2VyaW5mbyJdLCJpYXQiOjE2MDgyNzAxMTQsImF6cCI6IjMwMWh6bUJBMnZ5ZzdnSlZiSEVMUlRDell0dUJrVU52Iiwic2NvcGUiOiJvcGVuaWQgcHJvZmlsZSBlbWFpbCJ9.iyOpr6Dxgs5yBKuUKJFvbTTaFRo65r55eEHQfWgGt0H0iRzCx5D3kheDe29Da1aRClRfunrpoxhpr8EqeO7Pxg",
		validNamespaced: "eyJhbGciOiJFUzI1NiIsInR5cCI6IkpXVCJ9.eyJodHRwczovL21lcmN1cmUucm9ja3MvIjp7InB1Ymxpc2giOlsiZm9vIiwiYmFyIl0sInN1YnNjcmliZSI6WyJmb28iLCJiYXoiXX19.MczmR4h4eS_cetXZ-cP8NwONOpYzDec-Wijl0u78n9GCnqYFmYbWczln250fFuYYqbnHAbtX_br84YxBdoQv3Q",
	},
	{
		algorithm: "EdDSA",
		privateKey: `-----BEGIN PRIVATE KEY-----
MC4CAQAwBQYDK2VwBCIEIEYj1RXJNLVFPWeuXZfpZJBW/s/Z+gTIsP0SGRCOEHKo
-----END PRIVATE KEY-----
`,
		publicKey: `-----BEGIN PUBLIC KEY-----
MCowBQYDK2VwAyEAKdgAvlExrnPk8TYc9cNuk4fmruFOd88FYgg9M6SQKm4=
-----END PUBLIC KEY-----
`,
		certificate: `-----BEGIN CERTIFICATE-----
MIICIzCCAdWgAwIBAgIUJ1OPv+s3BuDm6amXrQimaDEq9AowBQYDK2VwMIGFMQsw
CQYDVQQGEwJVUzETMBEGA1UECAwKQ2FsaWZvcm5pYTEWMBQGA1UEBwwNU2FuIEZy
YW5jaXNjbzESMBAGA1UECgwJQWNtZSwgSW5jMRQwEgYDVQQDDAtleGFtcGxlLmNv
bTEfMB0GCSqGSIb3DQEJARYQYWNtZUBleGFtcGxlLmNvbTAgFw0yNDA5MTQwNjE2
MjdaGA8zMDIwMDgyMzA2MTYyN1owgYUxCzAJBgNVBAYTAlVTMRMwEQYDVQQIDApD
YWxpZm9ybmlhMRYwFAYDVQQHDA1TYW4gRnJhbmNpc2NvMRIwEAYDVQQKDAlBY21l
LCBJbmMxFDASBgNVBAMMC2V4YW1wbGUuY29tMR8wHQYJKoZIhvcNAQkBFhBhY21l
QGV4YW1wbGUuY29tMCowBQYDK2VwAyEAKdgAvlExrnPk8TYc9cNuk4fmruFOd88F
Ygg9M6SQKm6jUzBRMB0GA1UdDgQWBBS75Y11AoWgeHyumy6sNTJCozENuDAfBgNV
HSMEGDAWgBS75Y11AoWgeHyumy6sNTJCozENuDAPBgNVHRMBAf8EBTADAQH/MAUG
AytlcANBANLnIRgPfKYAzigLMsUOgEoZ80tMFimhsZpgsJ2pmmzjXoX5+Zaah+kj
x3wF0MFr23e1kD/sOFatjV6h5sBZNQo=
-----END CERTIFICATE-----
`,
		validEmpty: "eyJhbGciOiJFZERTQSIsInR5cCI6IkpXVCJ9.e30.p6y-JMVdkSrjtj1qChGi8Z5PQnAu8GiTJsq8_Txp7Yg_RATrJi6IgDlNaobyaxaHy_ypwS4G4RTmQ9mlPwFNDQ",
		valid:      "eyJhbGciOiJFZERTQSIsInR5cCI6IkpXVCJ9.eyJtZXJjdXJlIjp7InB1Ymxpc2giOlsiZm9vIiwiYmFyIl0sInN1YnNjcmliZSI6WyJmb28iLCJiYXoiXX19.A2EbfgruNGekfK-VTPDX_MsrYlJdvZcAF4K5i9aKy4US2Syo4tmn9yT7aYBBdRZNBkRDqhF1sF1u26pvMLlNAw",
		// jwt.ParseEdPublicKeyFromPEM() doesn't support certificates yet
		// validForCert: "eyJhbGciOiJFZERTQSIsInR5cCI6IkpXVCJ9.eyJodHRwczovL21lcmN1cmUucm9ja3MvIjp7InB1Ymxpc2giOlsiZm9vIiwiYmFyIl0sInN1YnNjcmliZSI6WyJmb28iLCJiYXoiXX0sImlzcyI6Imh0dHBzOi8vbWVyY3VyZS10ZXN0LmV1LmF1dGgwLmNvbS8iLCJzdWIiOiJhdXRoMHw1ZmRjM2U4OGUzYjA0YjAwNzZhNTQxM2MiLCJhdWQiOlsiaHR0cHM6Ly9tZXJjdXJlLnJvY2tzL2FwaSIsImh0dHBzOi8vbWVyY3VyZS10ZXN0LmV1LmF1dGgwLmNvbS91c2VyaW5mbyJdLCJpYXQiOjE2MDgyNzAxMTQsImF6cCI6IjMwMWh6bUJBMnZ5ZzdnSlZiSEVMUlRDell0dUJrVU52Iiwic2NvcGUiOiJvcGVuaWQgcHJvZmlsZSBlbWFpbCJ9.FBWmpbdYpuU58d3p-e_RPu-Szzj_ZPbZtwvHbUD6nQJOe83RTrsBbVpVnI54ISG6D4N5c2mLeksC_I7OAw1KCA",
		validForCert:    "",
		validNamespaced: "eyJhbGciOiJFZERTQSIsInR5cCI6IkpXVCJ9.eyJodHRwczovL21lcmN1cmUucm9ja3MvIjp7InB1Ymxpc2giOlsiZm9vIiwiYmFyIl0sInN1YnNjcmliZSI6WyJmb28iLCJiYXoiXX19.yBpIkxTSACRxEpFSiDOVhpSNRbhvhJy2ds90MycP9mK7oxiyRVyvZkRHRwbH26haa7PhR-HRzw828mGids2xDA",
	},
}

func TestAuthorizeMultipleAuthorizationHeader(t *testing.T) {
	t.Parallel()

	for _, testdata := range authTestData {
		t.Run(testdata.algorithm, func(t *testing.T) {
			t.Parallel()

			if testdata.certificate != "" {
				t.SkipNow()
			}

			r, _ := http.NewRequest(http.MethodGet, defaultHubURL, nil)
			r.Header.Add("Authorization", testdata.validEmpty)
			r.Header.Add("Authorization", testdata.validEmpty)

			h := createLegacyDummy(t, withSubscriberJWT(wrongKey, testdata.algorithm))

			claims, err := h.authorize(r, false)
			require.EqualError(t, err, `invalid "Authorization" HTTP header`)
			require.Nil(t, claims)
		})
	}
}

func TestAuthorizeAuthorizationHeaderTooShort(t *testing.T) {
	t.Parallel()

	for _, testdata := range authTestData {
		t.Run(testdata.algorithm, func(t *testing.T) {
			t.Parallel()

			if testdata.certificate != "" {
				t.SkipNow()
			}

			r, _ := http.NewRequest(http.MethodGet, defaultHubURL, nil)
			r.Header.Add("Authorization", "Bearer x")

			h := createLegacyDummy(t, withSubscriberJWT(wrongKey, testdata.algorithm))

			claims, err := h.authorize(r, false)
			require.EqualError(t, err, `invalid "Authorization" HTTP header`)
			require.Nil(t, claims)
		})
	}
}

func TestAuthorizeAuthorizationHeaderNoBearer(t *testing.T) {
	t.Parallel()

	for _, testdata := range authTestData {
		t.Run(testdata.algorithm, func(t *testing.T) {
			t.Parallel()

			if testdata.certificate != "" {
				t.SkipNow()
			}

			r, _ := http.NewRequest(http.MethodGet, defaultHubURL, nil)
			r.Header.Add("Authorization", "Greater "+testdata.validEmpty)

			h := createLegacyDummy(t, withSubscriberJWT(wrongKey, testdata.algorithm))

			claims, err := h.authorize(r, false)
			require.EqualError(t, err, `invalid "Authorization" HTTP header`)
			require.Nil(t, claims)
		})
	}
}

func TestAuthorizeAuthorizationHeaderInvalidAlg(t *testing.T) {
	t.Parallel()

	for _, testdata := range authTestData {
		t.Run(testdata.algorithm, func(t *testing.T) {
			t.Parallel()

			if testdata.certificate != "" {
				t.SkipNow()
			}

			r, _ := http.NewRequest(http.MethodGet, defaultHubURL, nil)
			r.Header.Add("Authorization", bearerPrefix+createDummyNoneSignedJWT())

			h := createLegacyDummy(t, withSubscriberJWT(wrongKey, testdata.algorithm))

			claims, err := h.authorize(r, false)
			require.Error(t, err)
			require.Regexp(t, "^invalid JWT: token signature is invalid: signing method none is invalid", err.Error())
			require.Nil(t, claims)
		})
	}
}

func TestAuthorizeAuthorizationHeaderInvalidKey(t *testing.T) {
	t.Parallel()

	for _, testdata := range authTestData {
		t.Run(testdata.algorithm, func(t *testing.T) {
			t.Parallel()

			if testdata.certificate != "" {
				t.SkipNow()
			}

			r, _ := http.NewRequest(http.MethodGet, defaultHubURL, nil)
			r.Header.Add("Authorization", bearerPrefix+testdata.validEmpty)

			h := createLegacyDummy(t, withSubscriberJWT(wrongKey, testdata.algorithm))

			claims, err := h.authorize(r, false)
			require.Error(t, err, testdata.algorithm)
			require.Regexp(t, "^invalid JWT: ", err.Error())
			require.Nil(t, claims)
		})
	}
}

func TestAuthorizeAuthorizationHeaderInvalidSignature(t *testing.T) {
	t.Parallel()

	for _, testdata := range authTestData {
		t.Run(testdata.algorithm, func(t *testing.T) {
			t.Parallel()

			r, _ := http.NewRequest(http.MethodGet, defaultHubURL, nil)
			r.Header.Add("Authorization", bearerPrefix+testdata.validEmpty[:len(testdata.validEmpty)-8]+"12345678")

			h := createLegacyDummy(t, withSubscriberJWT([]byte(testdata.publicKey), testdata.algorithm))

			claims, err := h.authorize(r, false)
			require.Error(t, err)
			require.Regexp(t, "^invalid JWT: token signature is invalid: ", err.Error())
			require.Nil(t, claims)
		})
	}
}

func TestAuthorizeAuthorizationHeaderNoContent(t *testing.T) {
	t.Setenv("GODEBUG", "rsa1024min=0")

	for _, testdata := range authTestData {
		t.Run(testdata.algorithm, func(t *testing.T) {
			r, _ := http.NewRequest(http.MethodGet, defaultHubURL, nil)
			r.Header.Add("Authorization", bearerPrefix+testdata.validEmpty)

			h := createLegacyDummy(t, withSubscriberJWT([]byte(testdata.publicKey), testdata.algorithm))

			// Without a mercure claim the token is not a 0.x one, so it gets the 1.x checks.
			claims, err := h.authorize(r, false)
			require.ErrorIs(t, err, ErrInvalidJWT)
			require.Nil(t, claims)
		})
	}
}

func TestAuthorizeAuthorizationHeader(t *testing.T) {
	t.Setenv("GODEBUG", "rsa1024min=0")

	for _, testdata := range authTestData {
		t.Run(testdata.algorithm, func(t *testing.T) {
			r, _ := http.NewRequest(http.MethodGet, defaultHubURL, nil)
			r.Header.Add("Authorization", bearerPrefix+testdata.valid)

			h := createLegacyDummy(t, withSubscriberJWT([]byte(testdata.publicKey), testdata.algorithm))

			claims, err := h.authorize(r, false)
			require.NoError(t, err)
			assert.Equal(t, []string{"foo", "bar"}, matcherClaimPatterns(claims.Mercure.Publish))
			assert.Equal(t, []string{"foo", "baz"}, matcherClaimPatterns(claims.Mercure.Subscribe))
		})
	}
}

//nolint:dupl
func TestAuthorizeAuthorizationHeaderWithCert(t *testing.T) {
	t.Setenv("GODEBUG", "rsa1024min=0")

	for _, testdata := range authTestData {
		t.Run(testdata.algorithm, func(t *testing.T) {
			if testdata.validForCert == "" {
				t.SkipNow()
			}

			r, _ := http.NewRequest(http.MethodGet, defaultHubURL, nil)
			r.Header.Add("Authorization", bearerPrefix+testdata.validForCert)

			h := createLegacyDummy(t, withSubscriberJWT([]byte(testdata.certificate), testdata.algorithm))

			claims, err := h.authorize(r, false)
			require.NoError(t, err)
			assert.Equal(t, []string{"foo", "bar"}, matcherClaimPatterns(claims.Mercure.Publish))
			assert.Equal(t, []string{"foo", "baz"}, matcherClaimPatterns(claims.Mercure.Subscribe))
		})
	}
}

//nolint:dupl
func TestAuthorizeAuthorizationHeaderNamespaced(t *testing.T) {
	t.Setenv("GODEBUG", "rsa1024min=0")

	for _, testdata := range authTestData {
		t.Run(testdata.algorithm, func(t *testing.T) {
			if testdata.validNamespaced == "" {
				t.Skip()
			}

			r, _ := http.NewRequest(http.MethodGet, defaultHubURL, nil)
			r.Header.Add("Authorization", bearerPrefix+testdata.validNamespaced)

			h := createLegacyDummy(t, withSubscriberJWT([]byte(testdata.publicKey), testdata.algorithm))

			claims, err := h.authorize(r, false)
			require.NoError(t, err)
			assert.Equal(t, []string{"foo", "bar"}, matcherClaimPatterns(claims.Mercure.Publish))
			assert.Equal(t, []string{"foo", "baz"}, matcherClaimPatterns(claims.Mercure.Subscribe))
		})
	}
}

func TestAuthorizeAuthorizationHeaderWrongAlgorithm(t *testing.T) {
	t.Parallel()

	for idx, testdata := range authTestData {
		t.Run(testdata.algorithm, func(t *testing.T) {
			t.Parallel()

			r, _ := http.NewRequest(http.MethodGet, defaultHubURL, nil)
			r.Header.Add("Authorization", bearerPrefix+testdata.valid)

			nextIdx := (idx + 1) % len(authTestData)
			h := createLegacyDummy(t, withSubscriberJWT([]byte(authTestData[nextIdx].publicKey), authTestData[nextIdx].algorithm))

			claims, err := h.authorize(r, false)
			require.Error(t, err)
			require.Regexp(t, "^invalid JWT: token signature is invalid: signing method (.*) is invalid$", err.Error())
			assert.Nil(t, claims)
		})
	}
}

func TestAuthorizeAuthorizationQueryTooShort(t *testing.T) {
	t.Parallel()

	for _, testdata := range authTestData {
		t.Run(testdata.algorithm, func(t *testing.T) {
			t.Parallel()

			if testdata.certificate != "" {
				t.SkipNow()
			}

			r, _ := http.NewRequest(http.MethodGet, defaultHubURL, nil)
			query := r.URL.Query()
			query.Set("authorization", "x")
			r.URL.RawQuery = query.Encode()

			h := createLegacyDummy(t, withSubscriberJWT(wrongKey, testdata.algorithm))

			// A too-short deprecated "authorization" query parameter is ignored,
			// falling through to anonymous access.
			claims, err := h.authorize(r, false)
			require.NoError(t, err)
			require.Nil(t, claims)
		})
	}
}

func TestAuthorizeAuthorizationQueryInvalidAlg(t *testing.T) {
	t.Parallel()

	for _, testdata := range authTestData {
		t.Run(testdata.algorithm, func(t *testing.T) {
			t.Parallel()

			if testdata.certificate != "" {
				t.SkipNow()
			}

			r, _ := http.NewRequest(http.MethodGet, defaultHubURL, nil)
			query := r.URL.Query()
			query.Set("authorization", createDummyNoneSignedJWT())
			r.URL.RawQuery = query.Encode()

			h := createLegacyDummy(t, withSubscriberJWT(wrongKey, testdata.algorithm))

			claims, err := h.authorize(r, false)
			require.Error(t, err)
			require.Regexp(t, "^invalid JWT: token signature is invalid: signing method none is invalid", err.Error())
			require.Nil(t, claims)
		})
	}
}

func TestAuthorizeAuthorizationQueryInvalidKey(t *testing.T) {
	t.Parallel()

	for _, testdata := range authTestData {
		t.Run(testdata.algorithm, func(t *testing.T) {
			t.Parallel()

			if testdata.certificate != "" {
				t.SkipNow()
			}

			r, _ := http.NewRequest(http.MethodGet, defaultHubURL, nil)
			query := r.URL.Query()
			query.Set("authorization", testdata.validEmpty)
			r.URL.RawQuery = query.Encode()

			h := createLegacyDummy(t, withSubscriberJWT(wrongKey, testdata.algorithm))

			claims, err := h.authorize(r, false)
			require.Error(t, err)
			require.Regexp(t, "^invalid JWT: ", err.Error())
			require.Nil(t, claims)
		})
	}
}

func TestAuthorizeAuthorizationQueryInvalidSignature(t *testing.T) {
	t.Parallel()

	for _, testdata := range authTestData {
		t.Run(testdata.algorithm, func(t *testing.T) {
			t.Parallel()

			r, _ := http.NewRequest(http.MethodGet, defaultHubURL, nil)
			query := r.URL.Query()
			query.Set("authorization", testdata.validEmpty[:len(testdata.validEmpty)-8]+"12345678")
			r.URL.RawQuery = query.Encode()

			h := createLegacyDummy(t, withSubscriberJWT([]byte(testdata.publicKey), testdata.algorithm))

			claims, err := h.authorize(r, false)
			require.Error(t, err)
			require.Regexp(t, "^invalid JWT: token signature is invalid: ", err.Error())
			require.Nil(t, claims)
		})
	}
}

func TestAuthorizeAuthorizationQueryNoContent(t *testing.T) {
	t.Setenv("GODEBUG", "rsa1024min=0")

	for _, testdata := range authTestData {
		t.Run(testdata.algorithm, func(t *testing.T) {
			r, _ := http.NewRequest(http.MethodGet, defaultHubURL, nil)
			query := r.URL.Query()
			query.Set("authorization", testdata.validEmpty)
			r.URL.RawQuery = query.Encode()

			h := createLegacyDummy(t, withSubscriberJWT([]byte(testdata.publicKey), testdata.algorithm))

			// Without a mercure claim the token is not a 0.x one, so it gets the 1.x checks.
			claims, err := h.authorize(r, false)
			require.ErrorIs(t, err, ErrInvalidJWT)
			require.Nil(t, claims)
		})
	}
}

func TestAuthorizeAuthorizationQuery(t *testing.T) {
	t.Setenv("GODEBUG", "rsa1024min=0")

	for _, testdata := range authTestData {
		t.Run(testdata.algorithm, func(t *testing.T) {
			r, _ := http.NewRequest(http.MethodGet, defaultHubURL, nil)
			query := r.URL.Query()
			query.Set("authorization", testdata.valid)
			r.URL.RawQuery = query.Encode()

			h := createLegacyDummy(t, withSubscriberJWT([]byte(testdata.publicKey), testdata.algorithm))

			claims, err := h.authorize(r, false)
			require.NoError(t, err)
			assert.Equal(t, []string{"foo", "bar"}, matcherClaimPatterns(claims.Mercure.Publish))
			assert.Equal(t, []string{"foo", "baz"}, matcherClaimPatterns(claims.Mercure.Subscribe))
		})
	}
}

//nolint:dupl
func TestAuthorizeAuthorizationQueryNamespaced(t *testing.T) {
	t.Setenv("GODEBUG", "rsa1024min=0")

	for _, testdata := range authTestData {
		t.Run(testdata.algorithm, func(t *testing.T) {
			if testdata.validNamespaced == "" {
				t.Skip()
			}

			r, _ := http.NewRequest(http.MethodGet, defaultHubURL, nil)
			query := r.URL.Query()
			query.Set("authorization", testdata.validNamespaced)
			r.URL.RawQuery = query.Encode()

			h := createLegacyDummy(t, withSubscriberJWT([]byte(testdata.publicKey), testdata.algorithm))

			claims, err := h.authorize(r, false)
			require.NoError(t, err)
			assert.Equal(t, []string{"foo", "bar"}, matcherClaimPatterns(claims.Mercure.Publish))
			assert.Equal(t, []string{"foo", "baz"}, matcherClaimPatterns(claims.Mercure.Subscribe))
		})
	}
}

//nolint:dupl
func TestAuthorizeAuthorizationQueryRsaWithCert(t *testing.T) {
	t.Setenv("GODEBUG", "rsa1024min=0")

	for _, testdata := range authTestData {
		t.Run(testdata.algorithm, func(t *testing.T) {
			if testdata.validForCert == "" {
				t.Skip()
			}

			r, _ := http.NewRequest(http.MethodGet, defaultHubURL, nil)
			query := r.URL.Query()
			query.Set("authorization", testdata.validForCert)
			r.URL.RawQuery = query.Encode()

			h := createLegacyDummy(t, withSubscriberJWT([]byte(testdata.certificate), testdata.algorithm))

			claims, err := h.authorize(r, false)
			require.NoError(t, err)
			assert.Equal(t, []string{"foo", "bar"}, matcherClaimPatterns(claims.Mercure.Publish))
			assert.Equal(t, []string{"foo", "baz"}, matcherClaimPatterns(claims.Mercure.Subscribe))
		})
	}
}

func TestAuthorizeAuthorizationQueryWrongAlgorithm(t *testing.T) {
	t.Setenv("GODEBUG", "rsa1024min=0")

	for idx, testdata := range authTestData {
		t.Run(testdata.algorithm, func(t *testing.T) {
			r, _ := http.NewRequest(http.MethodGet, defaultHubURL, nil)
			query := r.URL.Query()
			query.Set("authorization", testdata.valid)
			r.URL.RawQuery = query.Encode()

			nextIdx := (idx + 1) % len(authTestData)
			h := createLegacyDummy(t, withSubscriberJWT([]byte(authTestData[nextIdx].publicKey), authTestData[nextIdx].algorithm))

			claims, err := h.authorize(r, false)
			require.Error(t, err)
			require.Regexp(t, "^invalid JWT: token signature is invalid: signing method (.*) is invalid$", err.Error())
			require.Nil(t, claims)
		})
	}
}

func TestAuthorizeCookieInvalidAlg(t *testing.T) {
	t.Setenv("GODEBUG", "rsa1024min=0")

	for _, testdata := range authTestData {
		t.Run(testdata.algorithm, func(t *testing.T) {
			r, _ := http.NewRequest(http.MethodGet, defaultHubURL, nil)
			r.AddCookie(&http.Cookie{Name: defaultCookieName, Value: createDummyNoneSignedJWT()})

			h := createLegacyDummy(t, withSubscriberJWT([]byte(testdata.publicKey), testdata.algorithm))

			claims, err := h.authorize(r, false)
			require.EqualError(t, err, "invalid JWT: token signature is invalid: signing method none is invalid")
			require.Nil(t, claims)
		})
	}
}

func TestAuthorizeCookieInvalidKey(t *testing.T) {
	t.Parallel()

	for _, testdata := range authTestData {
		t.Run(testdata.algorithm, func(t *testing.T) {
			t.Parallel()

			if testdata.certificate != "" {
				t.SkipNow()
			}

			r, _ := http.NewRequest(http.MethodGet, defaultHubURL, nil)
			r.AddCookie(&http.Cookie{Name: defaultCookieName, Value: testdata.validEmpty})

			h := createLegacyDummy(t, withSubscriberJWT(wrongKey, testdata.algorithm))

			claims, err := h.authorize(r, false)
			require.Error(t, err)
			require.Regexp(t, "^invalid JWT: ", err.Error())
			require.Nil(t, claims)
		})
	}
}

func TestAuthorizeCookieInvalidSignature(t *testing.T) {
	t.Setenv("GODEBUG", "rsa1024min=0")

	for _, testdata := range authTestData {
		t.Run(testdata.algorithm, func(t *testing.T) {
			r, _ := http.NewRequest(http.MethodGet, defaultHubURL, nil)
			r.AddCookie(&http.Cookie{Name: defaultCookieName, Value: testdata.validEmpty[:len(testdata.validEmpty)-8] + "12345678"})

			h := createLegacyDummy(t, withSubscriberJWT([]byte(testdata.publicKey), testdata.algorithm))

			claims, err := h.authorize(r, false)
			require.Error(t, err)
			require.Regexp(t, "^invalid JWT: token signature is invalid: ", err.Error())
			require.Nil(t, claims)
		})
	}
}

func TestAuthorizeCookieNoContent(t *testing.T) {
	t.Setenv("GODEBUG", "rsa1024min=0")

	for _, testdata := range authTestData {
		t.Run(testdata.algorithm, func(t *testing.T) {
			r, _ := http.NewRequest(http.MethodGet, defaultHubURL, nil)
			r.AddCookie(&http.Cookie{Name: defaultCookieName, Value: testdata.validEmpty})

			h := createLegacyDummy(t, withSubscriberJWT([]byte(testdata.publicKey), testdata.algorithm))

			// Without a mercure claim the token is not a 0.x one, so it gets the 1.x checks.
			claims, err := h.authorize(r, false)
			require.ErrorIs(t, err, ErrInvalidJWT)
			require.Nil(t, claims)
		})
	}
}

func TestAuthorizeCookie(t *testing.T) {
	t.Setenv("GODEBUG", "rsa1024min=0")

	for _, testdata := range authTestData {
		t.Run(testdata.algorithm, func(t *testing.T) {
			r, _ := http.NewRequest(http.MethodGet, defaultHubURL, nil)
			r.AddCookie(&http.Cookie{Name: defaultCookieName, Value: testdata.valid})

			h := createLegacyDummy(t, withSubscriberJWT([]byte(testdata.publicKey), testdata.algorithm))

			claims, err := h.authorize(r, false)
			require.NoError(t, err)
			assert.Equal(t, []string{"foo", "bar"}, matcherClaimPatterns(claims.Mercure.Publish))
			assert.Equal(t, []string{"foo", "baz"}, matcherClaimPatterns(claims.Mercure.Subscribe))
		})
	}
}

// In compatibility mode, the pre-1.0 "mercureAuthorization" cookie name is
// accepted as a fallback when the configured cookie is absent.
func TestAuthorizeLegacyCookieName(t *testing.T) {
	t.Setenv("GODEBUG", "rsa1024min=0")

	for _, testdata := range authTestData {
		t.Run(testdata.algorithm, func(t *testing.T) {
			r, _ := http.NewRequest(http.MethodGet, defaultHubURL, nil)
			r.AddCookie(&http.Cookie{Name: "mercureAuthorization", Value: testdata.valid})

			h := createLegacyDummy(t, withSubscriberJWT([]byte(testdata.publicKey), testdata.algorithm))

			claims, err := h.authorize(r, false)
			require.NoError(t, err)
			assert.Equal(t, []string{"foo", "baz"}, matcherClaimPatterns(claims.Mercure.Subscribe))
		})
	}
}

func TestAuthorizeCookieNoOriginNoReferer(t *testing.T) {
	t.Setenv("GODEBUG", "rsa1024min=0")

	for _, testdata := range authTestData {
		t.Run(testdata.algorithm, func(t *testing.T) {
			r, _ := http.NewRequest(http.MethodPost, defaultHubURL, nil)
			r.AddCookie(&http.Cookie{Name: defaultCookieName, Value: testdata.valid})

			h := createLegacyDummy(t, withSubscriberJWT([]byte(testdata.publicKey), testdata.algorithm))

			claims, err := h.authorize(r, false)
			require.EqualError(t, err, `an "Origin" or a "Referer" HTTP header must be present to use the cookie-based authorization mechanism`)
			require.Nil(t, claims)
		})
	}
}

func TestAuthorizeCookieOriginNotAllowed(t *testing.T) {
	t.Parallel()

	for _, testdata := range authTestData {
		t.Run(testdata.algorithm, func(t *testing.T) {
			t.Parallel()

			r, _ := http.NewRequest(http.MethodPost, defaultHubURL, nil)
			r.Header.Add("Origin", "https://example.com")
			r.AddCookie(&http.Cookie{Name: defaultCookieName, Value: testdata.valid})

			h := createLegacyDummy(t, withSubscriberJWT([]byte(testdata.publicKey), testdata.algorithm), WithPublishOrigins([]string{"https://example.net"}))

			claims, err := h.authorize(r, true)
			require.EqualError(t, err, `"https://example.com": origin not allowed to post updates`)
			require.Nil(t, claims)
		})
	}
}

func TestAuthorizeCookieRefererNotAllowed(t *testing.T) {
	t.Parallel()

	for _, testdata := range authTestData {
		t.Run(testdata.algorithm, func(t *testing.T) {
			t.Parallel()

			r, _ := http.NewRequest(http.MethodPost, defaultHubURL, nil)
			r.Header.Add("Referer", "https://example.com/foo/bar")
			r.AddCookie(&http.Cookie{Name: defaultCookieName, Value: testdata.valid})

			h := createLegacyDummy(t, withSubscriberJWT([]byte(testdata.publicKey), testdata.algorithm), WithPublishOrigins([]string{"https://example.net"}))

			claims, err := h.authorize(r, true)
			require.EqualError(t, err, `"https://example.com": origin not allowed to post updates`)
			require.Nil(t, claims)
		})
	}
}

func TestAuthorizeCookieInvalidReferer(t *testing.T) {
	t.Parallel()

	for _, testdata := range authTestData {
		t.Run(testdata.algorithm, func(t *testing.T) {
			t.Parallel()

			r, _ := http.NewRequest(http.MethodPost, defaultHubURL, nil)
			r.Header.Add("Referer", "https://192.168.0.%31/")
			r.AddCookie(&http.Cookie{Name: defaultCookieName, Value: testdata.valid})

			h := createLegacyDummy(t, withSubscriberJWT([]byte(testdata.publicKey), testdata.algorithm), WithPublishOrigins([]string{"https://example.net"}))

			claims, err := h.authorize(r, true)
			require.EqualError(t, err, `unable to parse referer: parse "https://192.168.0.%31/": invalid URL escape "%31"`)
			require.Nil(t, claims)
		})
	}
}

func TestAuthorizeCookieOriginHasPriority(t *testing.T) {
	t.Setenv("GODEBUG", "rsa1024min=0")

	for _, testdata := range authTestData {
		t.Run(testdata.algorithm, func(t *testing.T) {
			r, _ := http.NewRequest(http.MethodPost, defaultHubURL, nil)
			r.Header.Add("Origin", "https://example.net")
			r.Header.Add("Referer", "https://example.com")
			r.AddCookie(&http.Cookie{Name: defaultCookieName, Value: testdata.valid})

			h := createLegacyDummy(t, withPublisherJWT([]byte(testdata.publicKey), testdata.algorithm), WithPublishOrigins([]string{"https://example.net"}), WithCookieName(defaultCookieName))

			claims, err := h.authorize(r, true)
			require.NoError(t, err)
			assert.Equal(t, []string{"foo", "bar"}, matcherClaimPatterns(claims.Mercure.Publish))
			assert.Equal(t, []string{"foo", "baz"}, matcherClaimPatterns(claims.Mercure.Subscribe))
		})
	}
}

func TestAuthorizeAllOriginsAllowed(t *testing.T) {
	t.Setenv("GODEBUG", "rsa1024min=0")

	for _, testdata := range authTestData {
		t.Run(testdata.algorithm, func(t *testing.T) {
			r, _ := http.NewRequest(http.MethodPost, defaultHubURL, nil)
			r.Header.Add("Origin", "https://example.com")
			r.AddCookie(&http.Cookie{Name: defaultCookieName, Value: testdata.valid})

			h := createLegacyDummy(t, withPublisherJWT([]byte(testdata.publicKey), testdata.algorithm), WithPublishOrigins([]string{"*"}))

			_, err := h.authorize(r, true)
			require.NoError(t, err)
		})
	}
}

func TestAuthorizeWildcardOrigins(t *testing.T) {
	t.Setenv("GODEBUG", "rsa1024min=0")

	for _, testdata := range authTestData {
		t.Run(testdata.algorithm, func(t *testing.T) {
			r, _ := http.NewRequest(http.MethodPost, defaultHubURL, nil)
			r.Header.Add("Origin", "https://foo.example.com")
			r.AddCookie(&http.Cookie{Name: defaultCookieName, Value: testdata.valid})

			h := createLegacyDummy(t, withPublisherJWT([]byte(testdata.publicKey), testdata.algorithm), WithPublishOrigins([]string{"https://*.example.com"}))

			_, err := h.authorize(r, true)
			require.NoError(t, err)
		})
	}
}

func TestAuthorizeCustomCookieName(t *testing.T) {
	t.Setenv("GODEBUG", "rsa1024min=0")

	for _, testdata := range authTestData {
		t.Run(testdata.algorithm, func(t *testing.T) {
			r, _ := http.NewRequest(http.MethodPost, defaultHubURL, nil)
			r.Header.Add("Origin", "https://example.com")
			r.AddCookie(&http.Cookie{Name: "foo", Value: testdata.valid})

			h := createLegacyDummy(t, withPublisherJWT([]byte(testdata.publicKey), testdata.algorithm), WithPublishOrigins([]string{"*"}), WithCookieName("foo"))

			_, err := h.authorize(r, true)
			require.NoError(t, err)
		})
	}
}

// canReceive/canDispatch were replaced by mercureAuthz.grants/grantsAll; the
// grant matrix is covered by TestMercureAuthzGrants in
// authorizationdetails_test.go.

func TestLegacyPayloadIgnoredOutsideCompatibilityMode(t *testing.T) {
	t.Parallel()

	tms, err := NewTopicMatcherStore(0)
	require.NoError(t, err)

	h, err := NewHub(t.Context(),
		WithIssuers([]Issuer{{
			Identifier: testIssuer,
			Subscriber: Static{Key: []byte("subscriber"), Algorithm: "HS256"},
		}}),
		WithResourceIdentifier(testResourceIdentifier),
		WithTopicMatcherStore(tms),
	)
	require.NoError(t, err)

	token := jwt.New(jwt.SigningMethodHS256)
	token.Header["typ"] = atJWTType
	token.Claims = &claims{
		Issuer:    testIssuer,
		Audience:  jwt.ClaimStrings{testResourceIdentifier},
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		Mercure:   mercureClaim{Payload: map[string]any{"ip": "192.0.2.1"}},
		AuthorizationDetails: []authorizationDetail{{
			Type:    authorizationDetailTypeMercure,
			Actions: []mercureAction{actionSubscribe},
			Topics:  stringsToDetailTopics([]string{"https://example.com/books/1"}),
		}},
	}

	encoded, err := token.SignedString([]byte("subscriber"))
	require.NoError(t, err)

	c, err := h.validateJWT(encoded, false, testResourceIdentifier)
	require.NoError(t, err)
	assert.Nil(t, c.Mercure.Payload)

	s := NewSubscriber(nil, tms)
	s.Claims = c
	s.SetMatchers([]TopicMatcher{{Type: MatcherTypeExact, Pattern: "https://example.com/books/1"}}, nil)
	require.Len(t, s.SubscriptionPayloads, 1)
	assert.Nil(t, s.SubscriptionPayloads[0])
}

func TestLegacyPayloadIgnoredBesideAuthorizationDetails(t *testing.T) {
	t.Parallel()

	tms, err := NewTopicMatcherStore(0)
	require.NoError(t, err)

	h := createLegacyDummy(t, WithTopicMatcherStore(tms), legacyVerifier(false, []byte("subscriber"), "HS256"))

	token := jwt.New(jwt.SigningMethodHS256)
	token.Header["typ"] = atJWTType
	token.Claims = &claims{
		Issuer:    testIssuer,
		Audience:  jwt.ClaimStrings{testResourceIdentifier},
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		Mercure:   mercureClaim{Payload: map[string]any{"ip": "192.0.2.1"}},
		AuthorizationDetails: []authorizationDetail{{
			Type:    authorizationDetailTypeMercure,
			Actions: []mercureAction{actionSubscribe},
			Topics:  stringsToDetailTopics([]string{"https://example.com/books/1"}),
		}},
	}

	encoded, err := token.SignedString([]byte("subscriber"))
	require.NoError(t, err)

	c, err := h.validateJWT(encoded, false, testResourceIdentifier)
	require.NoError(t, err)
	assert.Nil(t, c.Mercure.Payload)
}

// TestCompatModeEmptyResourceIdentifierAcceptsToken ensures a hub started in
// compatibility mode without a resource identifier does not enforce an empty
// audience, which would reject every otherwise-valid legacy token.
func TestCompatModeEmptyResourceIdentifierAcceptsToken(t *testing.T) {
	t.Parallel()

	tms, err := NewTopicMatcherStore(0)
	require.NoError(t, err)

	h, err := NewHub(t.Context(),
		WithIssuers([]Issuer{{
			Identifier: testIssuer,
			Subscriber: Static{Key: []byte("subscriber"), Algorithm: jwt.SigningMethodHS256.Name},
		}}),
		WithProtocolVersionCompatibility(7),
		WithTopicMatcherStore(tms),
	)
	require.NoError(t, err)
	require.Empty(t, h.resourceIdentifier)

	// A well-formed at+jwt token with an audience the hub does not know must
	// still be accepted, since no audience is enforced.
	token := mintAccessToken([]byte("subscriber"), "https://some.other.audience/", nil)

	r, _ := http.NewRequest(http.MethodGet, defaultHubURL, nil)
	r.Header.Add("Authorization", bearerPrefix+token)

	claims, err := h.authorize(r, false)
	require.NoError(t, err)
	require.NotNil(t, claims)
}

// Compatibility mode relaxes RFC 9068 for 0.x tokens only: a token carrying
// authorization_details gets the modern checks.
func TestCompatModeValidatesAuthorizationDetailsTokens(t *testing.T) {
	t.Parallel()

	details := []authorizationDetail{{
		Type:    authorizationDetailTypeMercure,
		Actions: []mercureAction{actionSubscribe},
		Topics:  stringsToDetailTopics([]string{"https://example.com/books/1"}),
	}}

	for _, tc := range []struct {
		name  string
		alter func(*jwt.Token, *claims)
		valid bool
	}{
		{"valid", func(*jwt.Token, *claims) {}, true},
		{"no typ", func(tok *jwt.Token, _ *claims) { delete(tok.Header, "typ") }, false},
		{"no exp", func(_ *jwt.Token, c *claims) { c.ExpiresAt = nil }, false},
		{"other audience", func(_ *jwt.Token, c *claims) { c.Audience = jwt.ClaimStrings{"https://other.example.com/"} }, false},
		{"untrusted issuer", func(_ *jwt.Token, c *claims) { c.Issuer = "https://other.example.com" }, false},
		{"legacy", func(tok *jwt.Token, c *claims) {
			delete(tok.Header, "typ")

			*c = claims{Mercure: mercureClaim{Payload: "legacy"}}
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			c := &claims{
				Issuer:               testIssuer,
				Audience:             jwt.ClaimStrings{testResourceIdentifier},
				ExpiresAt:            jwt.NewNumericDate(time.Now().Add(time.Hour)),
				AuthorizationDetails: details,
			}
			token := jwt.New(jwt.SigningMethodHS256)
			token.Header["typ"] = atJWTType
			tc.alter(token, c)
			token.Claims = c

			encoded, err := token.SignedString([]byte("subscriber"))
			require.NoError(t, err)

			_, err = createLegacyDummy(t).validateJWT(encoded, false, testResourceIdentifier)
			if tc.valid {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, ErrInvalidJWT)
			}
		})
	}
}

// A 1.x token must not travel through a carrier only 0.x clients use.
func TestCompatModeRejectsAuthorizationDetailsTokenInLegacyCarrier(t *testing.T) {
	t.Parallel()

	token := mintAccessToken([]byte("subscriber"), testResourceIdentifier, []authorizationDetail{{
		Type:    authorizationDetailTypeMercure,
		Actions: []mercureAction{actionSubscribe},
		Topics:  stringsToDetailTopics([]string{"https://example.com/books/1"}),
	}})
	h := createLegacyDummy(t)

	header, _ := http.NewRequest(http.MethodGet, defaultHubURL, nil)
	header.Header.Add("Authorization", bearerPrefix+token)
	_, err := h.authorize(header, false)
	require.NoError(t, err)

	query, _ := http.NewRequest(http.MethodGet, defaultHubURL+"?authorization="+token, nil)
	_, err = h.authorize(query, false)
	require.ErrorIs(t, err, ErrInvalidJWT)

	cookie, _ := http.NewRequest(http.MethodGet, defaultHubURL, nil)
	cookie.AddCookie(&http.Cookie{Name: legacyCookieName, Value: token})
	_, err = h.authorize(cookie, false)
	require.ErrorIs(t, err, ErrInvalidJWT)
}

// Under the implicit issuer of the deprecated directives, a 1.x token may
// carry any iss but must carry one, and a null mercure claim is no 0.x claim.
func TestCompatModeImplicitIssuer(t *testing.T) {
	t.Parallel()

	h := createLegacyDummy(t, withSubscriberJWT([]byte("subscriber"), "HS256"))

	for _, tc := range []struct {
		name   string
		claims jwt.MapClaims
		valid  bool
	}{
		{"any issuer", jwt.MapClaims{"iss": "https://issuer.example.com"}, true},
		{"no issuer", jwt.MapClaims{}, false},
		// Only the 0.x relaxation would excuse the missing typ.
		{"null mercure claim", jwt.MapClaims{"iss": "https://issuer.example.com", "mercure": nil}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tc.claims["aud"] = testResourceIdentifier
			tc.claims["exp"] = time.Now().Add(time.Hour).Unix()
			tc.claims["authorization_details"] = []map[string]any{{
				"type":    authorizationDetailTypeMercure,
				"actions": []string{"subscribe"},
				"topics":  []map[string]string{{"match": "https://example.com/books/1"}},
			}}

			token := jwt.NewWithClaims(jwt.SigningMethodHS256, tc.claims)
			token.Header["typ"] = atJWTType

			if _, ok := tc.claims["mercure"]; ok {
				delete(tc.claims, "authorization_details")
				delete(token.Header, "typ")
			}

			encoded, err := token.SignedString([]byte("subscriber"))
			require.NoError(t, err)

			_, err = h.validateJWT(encoded, false, testResourceIdentifier)
			if tc.valid {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, ErrInvalidJWT)
			}
		})
	}
}

func TestAuthorizeAuthorizationQueryOversized(t *testing.T) {
	t.Parallel()

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"mercure": map[string]any{"subscribe": []string{"foo"}},
		"jti":     strings.Repeat("a", maxCompactJWSLen),
	})
	s, err := token.SignedString([]byte("!ChangeMe!"))
	require.NoError(t, err)

	r, _ := http.NewRequest(http.MethodGet, defaultHubURL, nil)
	query := r.URL.Query()
	query.Set("authorization", s)
	r.URL.RawQuery = query.Encode()

	h := createLegacyDummy(t, withSubscriberJWT([]byte("!ChangeMe!"), "HS256"))

	_, err = h.authorize(r, false)
	require.ErrorIs(t, err, ErrInvalidJWT)
	require.ErrorContains(t, err, "exceeds")
}
