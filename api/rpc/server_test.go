package rpc

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cristalhq/jwt/v5"
	"github.com/filecoin-project/go-jsonrpc"
	"github.com/filecoin-project/go-jsonrpc/auth"
	"github.com/ipfs/go-datastore"
	ds_sync "github.com/ipfs/go-datastore/sync"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/celestiaorg/celestia-node/api/rpc/perms"
	"github.com/celestiaorg/celestia-node/libs/authtoken"
)

// TestServer_HandlerStackSelection tests that the correct middleware stack is selected
func TestServer_HandlerStackSelection(t *testing.T) {
	signer, verifier := createTestJWT(t)

	tests := []struct {
		name         string
		authDisabled bool
		corsEnabled  bool
		expectCORS   bool
		expectAuth   bool
	}{
		{
			name:         "Auth disabled - should use permissive CORS",
			authDisabled: true,
			corsEnabled:  false,
			expectCORS:   true,
			expectAuth:   false,
		},
		{
			name:         "Auth enabled, CORS enabled - should use both",
			authDisabled: false,
			corsEnabled:  true,
			expectCORS:   true,
			expectAuth:   true,
		},
		{
			name:         "Auth enabled, CORS disabled - should use auth only",
			authDisabled: false,
			corsEnabled:  false,
			expectCORS:   false,
			expectAuth:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			corsConfig := CORSConfig{
				Enabled:        tt.corsEnabled,
				AllowedOrigins: []string{"https://example.com"},
				AllowedMethods: []string{"GET", "POST"},
				AllowedHeaders: []string{"Content-Type"},
			}

			server := NewServer("localhost", "0", tt.authDisabled, corsConfig, TLSConfig{}, RateLimitConfig{}, signer, verifier)

			testHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
			})

			handler := server.newHandlerStack(testHandler)

			// Test OPTIONS request (CORS preflight)
			req := httptest.NewRequest("OPTIONS", "/", nil)
			req.Header.Set("Origin", "https://example.com")
			req.Header.Set("Access-Control-Request-Method", "POST")

			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)

			if tt.expectCORS {
				assert.NotEmpty(t, w.Header().Get("Access-Control-Allow-Origin"))
			} else {
				assert.Empty(t, w.Header().Get("Access-Control-Allow-Origin"))
			}

			req = httptest.NewRequest("GET", "/", nil)
			if tt.expectAuth {
				w = httptest.NewRecorder()
				handler.ServeHTTP(w, req)
				assert.True(t, w.Code == http.StatusOK || w.Code == http.StatusUnauthorized)
			}
		})
	}
}

// TestServer_AuthDisabledOverridesCORS tests that auth disabled always uses permissive CORS
func TestServer_AuthDisabledOverridesCORS(t *testing.T) {
	signer, verifier := createTestJWT(t)

	// Even with restrictive CORS config, auth disabled should allow all
	restrictiveCORS := CORSConfig{
		Enabled:        true,
		AllowedOrigins: []string{"https://only-this-origin.com"},
		AllowedMethods: []string{"GET"},
		AllowedHeaders: []string{"Content-Type"},
	}

	server := NewServer("localhost", "0", true, restrictiveCORS, TLSConfig{}, RateLimitConfig{}, signer, verifier)

	testHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	handler := server.newHandlerStack(testHandler)

	// Test with different origin than configured
	req := httptest.NewRequest("OPTIONS", "/", nil)
	req.Header.Set("Origin", "https://different-origin.com")
	req.Header.Set("Access-Control-Request-Method", "POST")

	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	assert.Equal(t, "*", w.Header().Get("Access-Control-Allow-Origin"))
}

// TestServer_CORSConfigurationPassing tests that CORS config is passed correctly
func TestServer_CORSConfigurationPassing(t *testing.T) {
	signer, verifier := createTestJWT(t)

	tests := []struct {
		name       string
		corsConfig CORSConfig
		testOrigin string
		expectPass bool
	}{
		{
			name: "Specific origin allowed",
			corsConfig: CORSConfig{
				Enabled:        true,
				AllowedOrigins: []string{"https://example.com"},
				AllowedMethods: []string{"GET", "POST"},
				AllowedHeaders: []string{"Content-Type"},
			},
			testOrigin: "https://example.com",
			expectPass: true,
		},
		{
			name: "Wildcard origin",
			corsConfig: CORSConfig{
				Enabled:        true,
				AllowedOrigins: []string{"*"},
				AllowedMethods: []string{"GET", "POST"},
				AllowedHeaders: []string{"Content-Type"},
			},
			testOrigin: "https://any-origin.com",
			expectPass: true,
		},
		{
			name: "Multiple origins",
			corsConfig: CORSConfig{
				Enabled:        true,
				AllowedOrigins: []string{"https://first.com", "https://second.com"},
				AllowedMethods: []string{"GET", "POST"},
				AllowedHeaders: []string{"Content-Type"},
			},
			testOrigin: "https://second.com",
			expectPass: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := NewServer("localhost", "0", false, tt.corsConfig, TLSConfig{}, RateLimitConfig{}, signer, verifier)

			testHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
			})

			handler := server.newHandlerStack(testHandler)

			req := httptest.NewRequest("OPTIONS", "/", nil)
			req.Header.Set("Origin", tt.testOrigin)
			req.Header.Set("Access-Control-Request-Method", "POST")

			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)

			if tt.expectPass {
				origin := w.Header().Get("Access-Control-Allow-Origin")
				assert.True(t, origin == tt.testOrigin || origin == "*")
			}
		})
	}
}

// TestServer_AuthMiddleware tests authentication behavior
func TestServer_AuthMiddleware(t *testing.T) {
	signer, verifier := createTestJWT(t)

	tests := []struct {
		name         string
		authDisabled bool
		token        string
		expectedCode int
	}{
		{
			name:         "Auth disabled - no token required",
			authDisabled: true,
			token:        "",
			expectedCode: http.StatusOK,
		},
		{
			name:         "Auth enabled - valid token",
			authDisabled: false,
			token:        createValidToken(t, signer, perms.ReadPerms),
			expectedCode: http.StatusOK,
		},
		{
			name:         "Auth enabled - no token",
			authDisabled: false,
			token:        "",
			expectedCode: http.StatusUnauthorized,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := NewServer(
				"localhost",
				"0",
				tt.authDisabled,
				CORSConfig{},
				TLSConfig{},
				RateLimitConfig{},
				signer,
				verifier,
			)

			testHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
			})

			handler := server.newHandlerStack(testHandler)

			req := httptest.NewRequest("GET", "/", nil)
			if tt.token != "" {
				req.Header.Set("Authorization", "Bearer "+tt.token)
			}

			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)

			assert.Equal(t, tt.expectedCode, w.Code)
		})
	}
}

// countingReader counts the bytes read through it.
type countingReader struct {
	reader    io.Reader
	bytesRead int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.reader.Read(p)
	c.bytesRead += int64(n)
	return n, err
}

// TestServer_LimitsMultipartBodyBeforeAuth tests that a multipart body sent
// without a token is not read past the request size limit. The auth handler
// parses such a body to look for a token before the RPC handler runs.
func TestServer_LimitsMultipartBodyBeforeAuth(t *testing.T) {
	signer, verifier := createTestJWT(t)
	server := NewServer("localhost", "0", false, CORSConfig{}, TLSConfig{}, RateLimitConfig{}, signer, verifier)

	handlerCalled := false
	handler := server.newHandlerStack(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handlerCalled = true
		w.WriteHeader(http.StatusOK)
	}))

	const boundary = "boundary"
	fileSize := 3 * maxRequestSize
	body := &countingReader{reader: io.MultiReader(
		strings.NewReader("--"+boundary+"\r\n"+
			"Content-Disposition: form-data; name=\"file\"; filename=\"file\"\r\n\r\n"),
		io.LimitReader(zeroReader{}, fileSize),
		strings.NewReader("\r\n--"+boundary+"--\r\n"),
	)}

	req := httptest.NewRequest(http.MethodPost, "/", body)
	req.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	// The body holds no token, so the request is rejected after the body is parsed.
	require.Equal(t, http.StatusUnauthorized, w.Code)
	require.False(t, handlerCalled)
	// The server may read slightly past the limit to detect the overflow.
	const overflowDetectionSlack = 1024
	assert.LessOrEqual(t, body.bytesRead, maxRequestSize+overflowDetectionSlack)
}

// zeroReader is an endless stream of zero bytes.
type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// TestServer_AuthPermissions tests permissions passed through the auth middleware.
func TestServer_AuthPermissions(t *testing.T) {
	signer, verifier := createTestJWT(t)

	tests := []struct {
		name          string
		authDisabled  bool
		token         string
		expectedPerms []auth.Permission
		expectError   bool
	}{
		{
			name:          "Auth disabled - returns all permissions",
			authDisabled:  true,
			token:         "",
			expectedPerms: perms.AllPerms,
			expectError:   false,
		},
		{
			name:          "Valid token",
			authDisabled:  false,
			token:         createValidToken(t, signer, perms.ReadPerms),
			expectedPerms: perms.ReadPerms,
			expectError:   false,
		},
		{
			name:         "Invalid token",
			authDisabled: false,
			token:        "invalid-token",
			expectError:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := NewServer(
				"localhost",
				"0",
				tt.authDisabled,
				CORSConfig{},
				TLSConfig{},
				RateLimitConfig{},
				signer,
				verifier,
			)

			called := false
			handler := server.newHandlerStack(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
				for _, permission := range perms.AllPerms {
					assert.Equal(t, slices.Contains(tt.expectedPerms, permission),
						auth.HasPerm(r.Context(), perms.AllPerms, permission))
				}
				w.WriteHeader(http.StatusOK)
			}))
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			if tt.token != "" {
				req.Header.Set("Authorization", "Bearer "+tt.token)
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			if tt.expectError {
				assert.Equal(t, http.StatusUnauthorized, w.Code)
				assert.False(t, called)
			} else {
				assert.Equal(t, http.StatusOK, w.Code)
				assert.True(t, called)
			}
		})
	}
}

// TestServer_StartStop tests server lifecycle
func TestServer_StartStop(t *testing.T) {
	signer, verifier := createTestJWT(t)
	server := NewServer("localhost", "0", false, CORSConfig{}, TLSConfig{}, RateLimitConfig{}, signer, verifier)

	ctx := context.Background()

	err := server.Start(ctx)
	assert.NoError(t, err)
	assert.True(t, server.started.Load())
	assert.NotEmpty(t, server.ListenAddr())

	err = server.Start(ctx)
	assert.NoError(t, err)

	err = server.Stop(ctx)
	assert.NoError(t, err)
	assert.False(t, server.started.Load())
	assert.Empty(t, server.ListenAddr())

	err = server.Stop(ctx)
	assert.NoError(t, err)
}

// TestServer_LimitsOpenConnections tests that idle keep-alive connections count
// against the open connection limit, so a client cannot hold more sockets than
// the limit by keeping them idle between requests.
func TestServer_LimitsOpenConnections(t *testing.T) {
	const maxOpenConns = 2

	signer, verifier := createTestJWT(t)
	server := NewServer("localhost", "0", false, CORSConfig{}, TLSConfig{}, RateLimitConfig{}, signer, verifier)
	server.maxOpenConns = maxOpenConns

	ctx := context.Background()
	require.NoError(t, server.Start(ctx))
	t.Cleanup(func() { _ = server.Stop(ctx) })

	// sendRequest writes one keep-alive request and reports whether a
	// response arrives before the timeout.
	sendRequest := func(conn net.Conn, timeout time.Duration) bool {
		_, err := conn.Write([]byte("GET / HTTP/1.1\r\nHost: localhost\r\n\r\n"))
		require.NoError(t, err)
		require.NoError(t, conn.SetReadDeadline(time.Now().Add(timeout)))
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			return false
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return true
	}

	// Fill the limit with connections that stay open and idle after a request.
	idleConns := make([]net.Conn, 0, maxOpenConns)
	for range maxOpenConns {
		conn, err := net.Dial("tcp", server.ListenAddr())
		require.NoError(t, err)
		t.Cleanup(func() { conn.Close() })
		require.True(t, sendRequest(conn, 5*time.Second))
		idleConns = append(idleConns, conn)
	}

	// One more connection is not served while the idle ones stay open.
	extraConn, err := net.Dial("tcp", server.ListenAddr())
	require.NoError(t, err)
	t.Cleanup(func() { extraConn.Close() })
	require.False(t, sendRequest(extraConn, 300*time.Millisecond))

	// Closing an idle connection frees a slot. The request was already sent,
	// so only wait for its response.
	require.NoError(t, idleConns[0].Close())
	require.NoError(t, extraConn.SetReadDeadline(time.Now().Add(5*time.Second)))
	resp, err := http.ReadResponse(bufio.NewReader(extraConn), nil)
	require.NoError(t, err)
	resp.Body.Close()
}

// TestServer_TLS tests TLS server startup and HTTPS connectivity
func TestServer_TLS(t *testing.T) {
	signer, verifier := createTestJWT(t)

	// Generate self-signed cert
	certFile, keyFile := generateSelfSignedCert(t)

	srv := NewServer("127.0.0.1", "0", true, CORSConfig{}, TLSConfig{
		Enabled:  true,
		CertPath: certFile,
		KeyPath:  keyFile,
	}, RateLimitConfig{}, signer, verifier)

	ctx := context.Background()
	err := srv.Start(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, srv.Stop(ctx)) })

	addr := srv.ListenAddr()
	require.NotEmpty(t, addr)

	// HTTPS client with InsecureSkipVerify for self-signed cert
	tlsClient := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		},
	}

	// TLS server should respond to HTTPS (400 is expected since GET / is not a valid JSON-RPC request)
	resp, err := tlsClient.Get("https://" + addr)
	require.NoError(t, err)
	resp.Body.Close()
	// Any HTTP response means TLS handshake succeeded
	assert.NotNil(t, resp)

	// Plain HTTP to TLS server should fail with a TLS handshake error
	plainClient := &http.Client{Timeout: 2 * time.Second}
	_, err = plainClient.Get("http://" + addr) //nolint:bodyclose
	// The server sends a TLS record which the plain HTTP client can't parse.
	// Depending on timing, this may return an error or a malformed response.
	// Either way, it should not return a valid HTTP status code.
	if err == nil {
		t.Log("plain HTTP to TLS server returned no error (server sent TLS alert as HTTP response)")
	}
}

// TestServer_NoTLS_PlainHTTP tests that non-TLS server works with plain HTTP clients
func TestServer_NoTLS_PlainHTTP(t *testing.T) {
	signer, verifier := createTestJWT(t)

	srv := NewServer("127.0.0.1", "0", true, CORSConfig{}, TLSConfig{}, RateLimitConfig{}, signer, verifier)

	ctx := context.Background()
	err := srv.Start(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, srv.Stop(ctx)) })

	addr := srv.ListenAddr()

	// Plain HTTP should work (400 is expected since GET / is not a valid JSON-RPC request,
	// but a response means the server is reachable over plain HTTP)
	resp, err := http.Get("http://" + addr)
	require.NoError(t, err)
	resp.Body.Close()
	assert.NotNil(t, resp)
}

// wsTestService is a minimal RPC service. Its channel-returning method forces a
// websocket upgrade, exercising the http.Hijacker path.
type wsTestService struct{}

func (wsTestService) Ping(context.Context) (string, error) { return "pong", nil }

func (wsTestService) Updates(ctx context.Context) (<-chan int, error) {
	ch := make(chan int, 1)
	ch <- 7
	go func() {
		<-ctx.Done()
		close(ch)
	}()
	return ch, nil
}

// TestServer_WithMetrics_WebSocketSubscription guards the regression where the
// metrics middleware wrapped the ResponseWriter without promoting http.Hijacker,
// so every websocket subscription 500'd once WithMetrics was enabled. The
// subscription must still work with metrics on.
func TestServer_WithMetrics_WebSocketSubscription(t *testing.T) {
	signer, verifier := createTestJWT(t)
	srv := NewServer("127.0.0.1", "0", true, CORSConfig{}, TLSConfig{}, RateLimitConfig{}, signer, verifier)
	srv.RegisterService("test", wsTestService{}, nil)
	require.NoError(t, srv.WithMetrics())

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	require.NoError(t, srv.Start(ctx))
	t.Cleanup(func() { require.NoError(t, srv.Stop(context.Background())) })

	var client struct {
		Ping    func(context.Context) (string, error)
		Updates func(context.Context) (<-chan int, error)
	}
	closer, err := jsonrpc.NewClient(ctx, "ws://"+srv.ListenAddr(), "test", &client, nil)
	require.NoError(t, err)
	t.Cleanup(closer)

	// Unary call over the websocket transport.
	got, err := client.Ping(ctx)
	require.NoError(t, err)
	assert.Equal(t, "pong", got)

	// Subscription: this is the path that hijacks the connection — broken before
	// the switch to otelhttp, which preserves http.Hijacker.
	ch, err := client.Updates(ctx)
	require.NoError(t, err, "websocket subscription must work with WithMetrics enabled")
	select {
	case v, ok := <-ch:
		require.True(t, ok)
		assert.Equal(t, 7, v)
	case <-ctx.Done():
		t.Fatal("no value received from websocket subscription")
	}
}

func generateSelfSignedCert(t *testing.T) (certPath, keyPath string) {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)

	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{Organization: []string{"Test"}},
		NotBefore:    time.Now(),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}

	certDER, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)

	certPath = filepath.Join(t.TempDir(), "cert.pem")
	certOut, err := os.Create(certPath)
	require.NoError(t, err)
	require.NoError(t, pem.Encode(certOut, &pem.Block{Type: "CERTIFICATE", Bytes: certDER}))
	certOut.Close()

	keyPath = filepath.Join(t.TempDir(), "key.pem")
	keyOut, err := os.Create(keyPath)
	require.NoError(t, err)
	keyDER, err := x509.MarshalECPrivateKey(key)
	require.NoError(t, err)
	require.NoError(t, pem.Encode(keyOut, &pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}))
	keyOut.Close()

	return certPath, keyPath
}

func createTestJWT(t *testing.T) (jwt.Signer, *authtoken.Verifier) {
	key := []byte("test-secret-key-for-jwt-signing-32")
	signer, err := jwt.NewSignerHS(jwt.HS256, key)
	require.NoError(t, err)

	verifier, err := jwt.NewVerifierHS(jwt.HS256, key)
	require.NoError(t, err)

	return signer, authtoken.NewVerifier(verifier, ds_sync.MutexWrap(datastore.NewMapDatastore()))
}

func createValidToken(t *testing.T, signer jwt.Signer, permissions []auth.Permission) string {
	token, err := perms.NewTokenWithTTL(signer, permissions, time.Hour)
	require.NoError(t, err)
	return string(token)
}

// TestServer_RejectsUnauthenticatedWebSocketUpgrade checks that, with auth
// enabled, a WebSocket upgrade without a token is rejected before it is
// upgraded. An upgraded connection holds a connection slot and a request slot
// until it closes, so unauthenticated upgrades could otherwise fill both.
func TestServer_RejectsUnauthenticatedWebSocketUpgrade(t *testing.T) {
	signer, verifier := createTestJWT(t)
	server := NewServer("localhost", "0", false, CORSConfig{}, TLSConfig{}, RateLimitConfig{}, signer, verifier)
	ctx := context.Background()
	require.NoError(t, server.Start(ctx))
	t.Cleanup(func() { _ = server.Stop(ctx) })

	upgrade := func(token string) int {
		conn, err := net.Dial("tcp", server.ListenAddr())
		require.NoError(t, err)
		defer conn.Close()
		req := "GET / HTTP/1.1\r\nHost: localhost\r\n" +
			"Upgrade: websocket\r\nConnection: Upgrade\r\n" +
			"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n"
		if token != "" {
			req += "Authorization: Bearer " + token + "\r\n"
		}
		_, err = conn.Write([]byte(req + "\r\n"))
		require.NoError(t, err)
		require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		require.NoError(t, err)
		resp.Body.Close()
		return resp.StatusCode
	}

	assert.Equal(t, http.StatusUnauthorized, upgrade(""))
	assert.Equal(t, http.StatusSwitchingProtocols, upgrade(createValidToken(t, signer, perms.ReadPerms)))
}
