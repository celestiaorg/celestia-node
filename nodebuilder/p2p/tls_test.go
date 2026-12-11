package p2p

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// writeCert writes a self-signed cert.pem and key.pem valid until notAfter.
func writeCert(t *testing.T, dir string, notAfter time.Time) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "bootstrapper.example.com"},
		NotBefore:    notAfter.Add(-365 * 24 * time.Hour),
		NotAfter:     notAfter,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	require.NoError(t, err)
	keyDER, err := x509.MarshalECPrivateKey(priv)
	require.NoError(t, err)
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	require.NoError(t, os.WriteFile(filepath.Join(dir, cert), certPEM, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, key), keyPEM, 0o600))
}

func TestTLSEnabled(t *testing.T) {
	t.Run("unset", func(t *testing.T) {
		t.Setenv(tlsPath, "")
		cfg, ok, err := tlsEnabled()
		require.NoError(t, err)
		require.False(t, ok)
		require.Nil(t, cfg)
	})

	t.Run("valid certificate", func(t *testing.T) {
		dir := t.TempDir()
		writeCert(t, dir, time.Now().Add(30*24*time.Hour))
		t.Setenv(tlsPath, dir)
		cfg, ok, err := tlsEnabled()
		require.NoError(t, err)
		require.True(t, ok)
		require.NotNil(t, cfg)
	})

	// An expired custom certificate is ignored, so that a bridge node falls
	// back to AutoTLS instead of serving a certificate no browser accepts.
	t.Run("expired certificate", func(t *testing.T) {
		dir := t.TempDir()
		writeCert(t, dir, time.Now().Add(-24*time.Hour))
		t.Setenv(tlsPath, dir)
		cfg, ok, err := tlsEnabled()
		require.NoError(t, err)
		require.False(t, ok)
		require.Nil(t, cfg)
	})
}
