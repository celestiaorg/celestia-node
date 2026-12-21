package authtoken

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"hash"
	"strings"
	"testing"
	"time"

	"github.com/cristalhq/jwt/v5"
	"github.com/filecoin-project/go-jsonrpc/auth"
	"github.com/ipfs/go-datastore"
	ds_sync "github.com/ipfs/go-datastore/sync"
	"github.com/stretchr/testify/require"

	"github.com/celestiaorg/celestia-node/api/rpc/perms"
)

// The tests in this file pin how auth tokens are encoded and verified. They build tokens by hand
// with the standard library, so they do not depend on the JWT library under test. If a JWT library
// bump or replacement changes the behavior, these tests fail.

const pinnedKey = "test-secret-key-for-jwt-signing-32"

var b64 = base64.RawURLEncoding

// handmadeToken signs header and claims with HMAC over "header.claims", as RFC 7515 describes.
func handmadeToken(t *testing.T, newHash func() hash.Hash, key, header, claims string) string {
	t.Helper()
	signingInput := b64.EncodeToString([]byte(header)) + "." + b64.EncodeToString([]byte(claims))
	mac := hmac.New(newHash, []byte(key))
	mac.Write([]byte(signingInput))
	return signingInput + "." + b64.EncodeToString(mac.Sum(nil))
}

func pinnedClaims(t *testing.T, allow []auth.Permission, expiresAt time.Time) string {
	t.Helper()
	claims, err := json.Marshal(&perms.JWTPayload{
		Allow:     allow,
		Nonce:     make([]byte, 32),
		ExpiresAt: expiresAt,
	})
	require.NoError(t, err)
	return string(claims)
}

const hs256Header = `{"alg":"HS256","typ":"JWT"}`

// verifyAll runs every entry point that parses a token and returns the permissions, or the
// error, that each one reports. All entry points must agree.
func verifyAll(t *testing.T, token string) ([]auth.Permission, error) {
	t.Helper()
	ctx := context.Background()
	_, verifier := testSigner(t)
	v := NewVerifier(verifier, ds_sync.MutexWrap(datastore.NewMapDatastore()))

	extracted, extractErr := ExtractSignedPermissions(verifier, token)
	verified, verifyErr := v.Verify(ctx, token)
	registered, release, registerErr := v.VerifyAndRegister(ctx, token, func() {})
	if release != nil {
		release()
	}

	require.Equal(t, extractErr == nil, verifyErr == nil, "ExtractSignedPermissions and Verify disagree")
	require.Equal(t, verifyErr == nil, registerErr == nil, "Verify and VerifyAndRegister disagree")
	if verifyErr != nil {
		require.Nil(t, release)
		return nil, verifyErr
	}
	require.Equal(t, extracted, verified)
	require.Equal(t, verified, registered)
	return verified, nil
}

func TestPinnedTokenFormat(t *testing.T) {
	signer, _ := testSigner(t)
	claims := &perms.JWTPayload{
		Allow:     perms.ReadWritePerms,
		Nonce:     make([]byte, 32),
		ExpiresAt: time.Date(2100, 1, 2, 3, 4, 5, 0, time.UTC),
	}
	built, err := jwt.NewBuilder(signer).Build(claims)
	require.NoError(t, err)

	// Tokens we issue are compact HS256 JWS with this exact header and JSON claims layout.
	want := handmadeToken(t, sha256.New, pinnedKey, hs256Header,
		`{"Allow":["public","read","write"],"Nonce":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=",`+
			`"ExpiresAt":"2100-01-02T03:04:05Z"}`)
	require.Equal(t, want, built.String())
}

func TestPinnedTokensStillVerify(t *testing.T) {
	// Users keep tokens on disk, so tokens issued by older releases must keep working.
	tests := []struct {
		name   string
		claims string
		want   []auth.Permission
	}{
		{
			name:   "no nonce and no expiry",
			claims: `{"Allow":["public","read"]}`,
			want:   perms.ReadPerms,
		},
		{
			name:   "zero expiry never expires",
			claims: pinnedClaims(t, perms.AllPerms, time.Time{}),
			want:   perms.AllPerms,
		},
		{
			name:   "future expiry",
			claims: pinnedClaims(t, perms.ReadWritePerms, time.Now().Add(time.Hour)),
			want:   perms.ReadWritePerms,
		},
		{
			name:   "unknown claims are ignored",
			claims: `{"Allow":["public"],"exp":1,"Extra":true}`,
			want:   perms.DefaultPerms,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			token := handmadeToken(t, sha256.New, pinnedKey, hs256Header, tc.claims)
			got, err := verifyAll(t, token)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestPinnedTokenRejections(t *testing.T) {
	readOnly := handmadeToken(t, sha256.New, pinnedKey, hs256Header, pinnedClaims(t, perms.ReadPerms, time.Time{}))
	parts := strings.Split(readOnly, ".")
	require.Len(t, parts, 3)
	adminClaims := b64.EncodeToString([]byte(pinnedClaims(t, perms.AllPerms, time.Time{})))

	tests := []struct {
		name  string
		token string
	}{
		{
			name:  "empty",
			token: "",
		},
		{
			name:  "alg none without signature",
			token: b64.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`)) + "." + adminClaims + ".",
		},
		{
			name: "alg none with a valid HS256 signature",
			token: handmadeToken(t, sha256.New, pinnedKey, `{"alg":"none","typ":"JWT"}`,
				pinnedClaims(t, perms.AllPerms, time.Time{})),
		},
		{
			name: "alg HS512 with the same key",
			token: handmadeToken(t, sha512.New, pinnedKey, `{"alg":"HS512","typ":"JWT"}`,
				pinnedClaims(t, perms.AllPerms, time.Time{})),
		},
		{
			name: "alg HS384 with the same key",
			token: handmadeToken(t, sha512.New384, pinnedKey, `{"alg":"HS384","typ":"JWT"}`,
				pinnedClaims(t, perms.AllPerms, time.Time{})),
		},
		{
			name:  "alg header is case sensitive",
			token: handmadeToken(t, sha256.New, pinnedKey, `{"alg":"hs256","typ":"JWT"}`, `{"Allow":["public"]}`),
		},
		{
			name:  "missing alg",
			token: handmadeToken(t, sha256.New, pinnedKey, `{"typ":"JWT"}`, `{"Allow":["public"]}`),
		},
		{
			name: "wrong key",
			token: handmadeToken(t, sha256.New, "another-secret-key-for-signing-32", hs256Header,
				pinnedClaims(t, perms.AllPerms, time.Time{})),
		},
		{
			name:  "claims swapped to admin, signature kept",
			token: parts[0] + "." + adminClaims + "." + parts[2],
		},
		{
			name:  "header changed, signature kept",
			token: b64.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT","kid":"x"}`)) + "." + parts[1] + "." + parts[2],
		},
		{
			name:  "signature removed",
			token: parts[0] + "." + parts[1] + ".",
		},
		{
			name:  "signature truncated",
			token: parts[0] + "." + parts[1] + "." + parts[2][:len(parts[2])-4],
		},
		{
			name:  "two segments",
			token: parts[0] + "." + parts[1],
		},
		{
			name:  "four segments",
			token: readOnly + "." + parts[2],
		},
		{
			name:  "standard base64 padding",
			token: readOnly + "=",
		},
		{
			name:  "trailing whitespace",
			token: readOnly + " ",
		},
		{
			name: "expired",
			token: handmadeToken(t, sha256.New, pinnedKey, hs256Header,
				pinnedClaims(t, perms.AllPerms, time.Now().Add(-time.Second))),
		},
		{
			name:  "claims are not a JSON object",
			token: handmadeToken(t, sha256.New, pinnedKey, hs256Header, `["admin"]`),
		},
		{
			name:  "Allow has the wrong type",
			token: handmadeToken(t, sha256.New, pinnedKey, hs256Header, `{"Allow":"admin"}`),
		},
	}

	// Sanity check: the untampered token is accepted.
	got, err := verifyAll(t, readOnly)
	require.NoError(t, err)
	require.Equal(t, perms.ReadPerms, got)

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := verifyAll(t, tc.token)
			require.Error(t, err)
			require.Nil(t, got)
		})
	}
}
