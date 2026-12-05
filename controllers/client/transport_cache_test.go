package client

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/grafana/grafana-operator/v5/api/v1beta1"
	"github.com/grafana/grafana-operator/v5/pkg/tk8s"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type connCounter struct {
	opened, closed atomic.Int32
}

func (c *connCounter) track(_ net.Conn, state http.ConnState) {
	switch state { //nolint:exhaustive
	case http.StateNew:
		c.opened.Add(1)
	case http.StateClosed:
		c.closed.Add(1)
	}
}

// newCountingServer starts a server recording its connections and the headers of the last request.
func newCountingServer(t *testing.T, useTLS bool) (*httptest.Server, *connCounter, *atomic.Pointer[http.Header]) {
	t.Helper()

	counter := &connCounter{}
	lastHeaders := &atomic.Pointer[http.Header]{}

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := r.Header.Clone()
		lastHeaders.Store(&h)
		w.WriteHeader(http.StatusOK)
	}))
	srv.Config.ConnState = counter.track

	if useTLS {
		srv.StartTLS()
	} else {
		srv.Start()
	}

	t.Cleanup(srv.Close)

	return srv, counter, lastHeaders
}

func newTestInstance(t *testing.T, name string) *v1beta1.Grafana {
	t.Helper()

	cr := &v1beta1.Grafana{
		Namespace: "transport-cache",
		Name:      name,
		UID:       types.UID(name + "-uid"),
	}

	t.Cleanup(func() { ForgetInstance(client.ObjectKeyFromObject(cr)) })

	return cr
}

func withCertSecret(cr *v1beta1.Grafana, secretName string) *v1beta1.Grafana {
	cr.Spec.Client = &v1beta1.GrafanaClient{
		TLS: &v1beta1.TLSConfig{CertSecretRef: &corev1.SecretReference{Name: secretName}},
	}

	return cr
}

func newCertSecret(namespace, name string, data map[string][]byte) *corev1.Secret {
	return &corev1.Secret{
		Namespace: namespace,
		Name:      name,
		Data:      data,
	}
}

func serverCAPEM(srv *httptest.Server) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
}

// newSelfSignedPEM returns a certificate, and its key, that no test server is signed by.
func newSelfSignedPEM(t *testing.T) (certPEM, keyPEM []byte) {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)

	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "unrelated"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
	}

	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)

	keyDER, err := x509.MarshalECPrivateKey(key)
	require.NoError(t, err)

	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
}

func doGet(t *testing.T, httpClient *http.Client, url string) error {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, http.NoBody)
	require.NoError(t, err)

	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}

	defer resp.Body.Close()

	_, err = io.Copy(io.Discard, resp.Body)
	require.NoError(t, err)

	return nil
}

func wrappedTransport(t *testing.T, httpClient *http.Client) *http.Transport {
	t.Helper()

	rt, ok := httpClient.Transport.(*instrumentedRoundTripper)
	require.True(t, ok)

	transport, ok := rt.wrapped.(*http.Transport)
	require.True(t, ok)

	return transport
}

func requireClosedConns(t *testing.T, counter *connCounter, want int32) {
	t.Helper()

	require.Eventually(t, func() bool { return counter.closed.Load() == want }, 5*time.Second, 10*time.Millisecond)
}

func TestNewHTTPClientReusesConnection(t *testing.T) {
	srv, counter, _ := newCountingServer(t, false)
	cl := tk8s.GetFakeClient(t)
	cr := newTestInstance(t, "reuse")

	first, err := NewHTTPClient(t.Context(), cl, cr)
	require.NoError(t, err)

	second, err := NewHTTPClient(t.Context(), cl, cr)
	require.NoError(t, err)

	assert.Same(t, wrappedTransport(t, first), wrappedTransport(t, second))

	for _, httpClient := range []*http.Client{first, second, first} {
		require.NoError(t, doGet(t, httpClient, srv.URL))
	}

	assert.EqualValues(t, 1, counter.opened.Load())
}

func TestInstanceTransportSettings(t *testing.T) {
	cl := tk8s.GetFakeClient(t)

	internal := newTestInstance(t, "internal")
	external := newTestInstance(t, "external")
	external.Spec.External = &v1beta1.External{URL: "https://grafana.example.com"}

	internalClient, err := NewHTTPClient(t.Context(), cl, internal)
	require.NoError(t, err)

	externalClient, err := NewHTTPClient(t.Context(), cl, external)
	require.NoError(t, err)

	transport := wrappedTransport(t, internalClient)
	assert.False(t, transport.DisableKeepAlives)
	assert.Equal(t, instanceMaxIdleConns, transport.MaxIdleConnsPerHost)
	assert.Equal(t, instanceMaxIdleConns, transport.MaxIdleConns)
	assert.Equal(t, instanceIdleConnTimeout, transport.IdleConnTimeout)
	assert.Nil(t, transport.TLSClientConfig)
	assert.Nil(t, transport.Proxy, "managed instances are reached without proxy")

	assert.NotNil(t, wrappedTransport(t, externalClient).Proxy, "external instances honor the proxy environment")
}

func TestInstancesNeverShareTransport(t *testing.T) {
	t.Run("separate connections to the same host", func(t *testing.T) {
		srv, counter, _ := newCountingServer(t, false)
		cl := tk8s.GetFakeClient(t)

		a, err := NewHTTPClient(t.Context(), cl, newTestInstance(t, "a"))
		require.NoError(t, err)

		b, err := NewHTTPClient(t.Context(), cl, newTestInstance(t, "b"))
		require.NoError(t, err)

		assert.NotSame(t, wrappedTransport(t, a), wrappedTransport(t, b))

		require.NoError(t, doGet(t, a, srv.URL))
		require.NoError(t, doGet(t, b, srv.URL))

		assert.EqualValues(t, 2, counter.opened.Load())
	})

	t.Run("same name in another namespace", func(t *testing.T) {
		cl := tk8s.GetFakeClient(t)

		a := newTestInstance(t, "same-name")
		b := newTestInstance(t, "same-name")
		b.Namespace = "transport-cache-other"

		t.Cleanup(func() { ForgetInstance(client.ObjectKeyFromObject(b)) })

		aClient, err := NewHTTPClient(t.Context(), cl, a)
		require.NoError(t, err)

		bClient, err := NewHTTPClient(t.Context(), cl, b)
		require.NoError(t, err)

		assert.NotSame(t, wrappedTransport(t, aClient), wrappedTransport(t, bClient))
	})

	t.Run("trust of one instance does not apply to another", func(t *testing.T) {
		srv, _, _ := newCountingServer(t, true)
		cl := tk8s.GetFakeClient(t)

		insecure := newTestInstance(t, "insecure")
		insecure.Spec.Client = &v1beta1.GrafanaClient{TLS: &v1beta1.TLSConfig{InsecureSkipVerify: true}}

		insecureClient, err := NewHTTPClient(t.Context(), cl, insecure)
		require.NoError(t, err)
		require.NoError(t, doGet(t, insecureClient, srv.URL))

		strictClient, err := NewHTTPClient(t.Context(), cl, newTestInstance(t, "strict"))
		require.NoError(t, err)

		err = doGet(t, strictClient, srv.URL)
		require.ErrorContains(t, err, "certificate")
	})

	t.Run("recreated instance gets a new transport", func(t *testing.T) {
		srv, counter, _ := newCountingServer(t, false)
		cl := tk8s.GetFakeClient(t)
		cr := newTestInstance(t, "recreated")

		before, err := NewHTTPClient(t.Context(), cl, cr)
		require.NoError(t, err)
		require.NoError(t, doGet(t, before, srv.URL))

		cr.UID = "another-uid"

		after, err := NewHTTPClient(t.Context(), cl, cr)
		require.NoError(t, err)

		assert.NotSame(t, wrappedTransport(t, before), wrappedTransport(t, after))
		requireClosedConns(t, counter, 1)
	})
}

func TestChangedTLSInputReplacesTransport(t *testing.T) {
	srv, counter, _ := newCountingServer(t, true)
	unrelatedCA, _ := newSelfSignedPEM(t)

	cr := withCertSecret(newTestInstance(t, "rotating"), "rotating-tls")
	secret := newCertSecret(cr.Namespace, "rotating-tls", map[string][]byte{"ca.crt": serverCAPEM(srv)})
	cl := tk8s.GetFakeClient(t, secret)

	trusted, err := NewHTTPClient(t.Context(), cl, cr)
	require.NoError(t, err)
	require.NoError(t, doGet(t, trusted, srv.URL))

	unchanged, err := NewHTTPClient(t.Context(), cl, cr)
	require.NoError(t, err)
	require.Same(t, wrappedTransport(t, trusted), wrappedTransport(t, unchanged))

	secret.Data["ca.crt"] = unrelatedCA
	require.NoError(t, cl.Update(t.Context(), secret))

	rotated, err := NewHTTPClient(t.Context(), cl, cr)
	require.NoError(t, err)

	assert.NotSame(t, wrappedTransport(t, trusted), wrappedTransport(t, rotated))
	requireClosedConns(t, counter, 1)

	err = doGet(t, rotated, srv.URL)
	require.ErrorContains(t, err, "certificate", "the connection trusted by the old CA must not be reused")

	t.Run("switching to insecureSkipVerify", func(t *testing.T) {
		cr.Spec.Client.TLS = &v1beta1.TLSConfig{InsecureSkipVerify: true}

		insecure, err := NewHTTPClient(t.Context(), cl, cr)
		require.NoError(t, err)

		assert.NotSame(t, wrappedTransport(t, rotated), wrappedTransport(t, insecure))
		require.NoError(t, doGet(t, insecure, srv.URL))
	})

	t.Run("switching back to verification", func(t *testing.T) {
		insecure, err := NewHTTPClient(t.Context(), cl, cr)
		require.NoError(t, err)

		withCertSecret(cr, "rotating-tls")

		strict, err := NewHTTPClient(t.Context(), cl, cr)
		require.NoError(t, err)

		assert.NotSame(t, wrappedTransport(t, insecure), wrappedTransport(t, strict))
		// The first trusted connection, the rejected handshake and now the unverified connection.
		requireClosedConns(t, counter, 3)

		err = doGet(t, strict, srv.URL)
		require.ErrorContains(t, err, "certificate", "the unverified connection must not be reused")
	})

	t.Run("switching proxy usage", func(t *testing.T) {
		managed, err := NewHTTPClient(t.Context(), cl, cr)
		require.NoError(t, err)

		cr.Spec.External = &v1beta1.External{URL: srv.URL}

		external, err := NewHTTPClient(t.Context(), cl, cr)
		require.NoError(t, err)
		assert.NotSame(t, wrappedTransport(t, managed), wrappedTransport(t, external))

		cr.Spec.External = nil

		managedAgain, err := NewHTTPClient(t.Context(), cl, cr)
		require.NoError(t, err)
		assert.NotSame(t, wrappedTransport(t, external), wrappedTransport(t, managedAgain))
	})
}

func TestNewHTTPClientInvalidTLS(t *testing.T) {
	cert, key := newSelfSignedPEM(t)

	const namespace = "transport-cache"

	cl := tk8s.GetFakeClient(t,
		newCertSecret(namespace, "valid", map[string][]byte{"ca.crt": cert, "tls.crt": cert, "tls.key": key}),
		newCertSecret(namespace, "no-data", nil),
		newCertSecret(namespace, "bad-ca", map[string][]byte{"ca.crt": []byte("not a certificate")}),
		newCertSecret(namespace, "bad-keypair", map[string][]byte{"tls.crt": cert, "tls.key": []byte("not a key")}),
		newCertSecret(namespace, "crt-only", map[string][]byte{"tls.crt": cert}),
		newCertSecret(namespace, "key-only", map[string][]byte{"tls.key": key}),
	)

	tests := []struct {
		secretName  string
		wantErrText string
	}{
		{secretName: "missing", wantErrText: "not found"},
		{secretName: "no-data", wantErrText: "empty credential secret"},
		{secretName: "bad-ca", wantErrText: "failed to add ca.crt"},
		{secretName: "bad-keypair", wantErrText: "cannot be parsed"},
		{secretName: "crt-only", wantErrText: "needs to be present together"},
		{secretName: "key-only", wantErrText: "needs to be present together"},
	}

	for _, tt := range tests {
		t.Run(tt.secretName, func(t *testing.T) {
			cr := withCertSecret(newTestInstance(t, "invalid-"+tt.secretName), tt.secretName)

			httpClient, err := NewHTTPClient(t.Context(), cl, cr)
			require.ErrorContains(t, err, tt.wantErrText)
			assert.Nil(t, httpClient)

			instanceTransports.mu.Lock()
			defer instanceTransports.mu.Unlock()

			assert.NotContains(t, instanceTransports.entries, client.ObjectKeyFromObject(cr))
		})
	}

	t.Run("broken rotation keeps failing instead of using the old transport", func(t *testing.T) {
		cr := withCertSecret(newTestInstance(t, "broken-rotation"), "valid")

		_, err := NewHTTPClient(t.Context(), cl, cr)
		require.NoError(t, err)

		cr.Spec.Client.TLS.CertSecretRef.Name = "bad-ca"

		for range 2 {
			_, err = NewHTTPClient(t.Context(), cl, cr)
			require.ErrorContains(t, err, "failed to add ca.crt")
		}
	})
}

func TestForgetInstance(t *testing.T) {
	srv, counter, _ := newCountingServer(t, false)
	cl := tk8s.GetFakeClient(t)
	cr := newTestInstance(t, "deleted")
	key := client.ObjectKeyFromObject(cr)

	before, err := NewHTTPClient(t.Context(), cl, cr)
	require.NoError(t, err)
	require.NoError(t, doGet(t, before, srv.URL))

	ForgetInstance(key)
	requireClosedConns(t, counter, 1)

	instanceTransports.mu.Lock()
	assert.NotContains(t, instanceTransports.entries, key)
	instanceTransports.mu.Unlock()

	assert.NotPanics(t, func() { ForgetInstance(key) }, "forgetting an unknown instance is a no-op")

	after, err := NewHTTPClient(t.Context(), cl, cr)
	require.NoError(t, err)
	assert.NotSame(t, wrappedTransport(t, before), wrappedTransport(t, after))

	t.Run("an instance used again after being forgotten is dropped once unused", func(t *testing.T) {
		require.NoError(t, doGet(t, after, srv.URL))

		instanceTransports.mu.Lock()
		entry := instanceTransports.entries[key]
		entry.lastUsed = time.Now().Add(-instanceTransportMaxUnused)
		instanceTransports.entries[key] = entry
		instanceTransports.mu.Unlock()

		other := newTestInstance(t, "other")

		_, err := NewHTTPClient(t.Context(), cl, other)
		require.NoError(t, err)

		instanceTransports.mu.Lock()
		assert.NotContains(t, instanceTransports.entries, key)
		assert.Contains(t, instanceTransports.entries, client.ObjectKeyFromObject(other))
		instanceTransports.mu.Unlock()

		requireClosedConns(t, counter, 2)
	})

	t.Run("using an instance keeps it", func(t *testing.T) {
		kept := newTestInstance(t, "kept")
		keptKey := client.ObjectKeyFromObject(kept)

		_, err := NewHTTPClient(t.Context(), cl, kept)
		require.NoError(t, err)

		instanceTransports.mu.Lock()
		entry := instanceTransports.entries[keptKey]
		entry.lastUsed = time.Now().Add(-instanceTransportMaxUnused)
		instanceTransports.entries[keptKey] = entry
		instanceTransports.mu.Unlock()

		_, err = NewHTTPClient(t.Context(), cl, kept)
		require.NoError(t, err)

		_, err = NewHTTPClient(t.Context(), cl, newTestInstance(t, "another"))
		require.NoError(t, err)

		instanceTransports.mu.Lock()
		assert.Contains(t, instanceTransports.entries, keptKey)
		instanceTransports.mu.Unlock()
	})
}

func TestNewGeneratedGrafanaClientReusesTLSConnection(t *testing.T) {
	srv, counter, lastHeaders := newCountingServer(t, true)

	cr := withCertSecret(newTestInstance(t, "generated"), "generated-tls")
	cr.Spec.External = &v1beta1.External{
		URL:    srv.URL,
		APIKey: &corev1.SecretKeySelector{Name: "generated-token", Key: "token"},
	}
	cr.Status.AdminURL = srv.URL

	cl := tk8s.GetFakeClient(t,
		newCertSecret(cr.Namespace, "generated-tls", map[string][]byte{"ca.crt": serverCAPEM(srv)}),
		newCertSecret(cr.Namespace, "generated-token", map[string][]byte{"token": []byte("token-value")}),
	)

	for range 2 {
		gClient, err := NewGeneratedGrafanaClient(t.Context(), cl, cr)
		require.NoError(t, err)

		health, err := gClient.Health.GetHealth()
		require.NoError(t, err)
		require.NotNil(t, health)
	}

	assert.Equal(t, "Bearer token-value", lastHeaders.Load().Get("Authorization"))
	assert.EqualValues(t, 1, counter.opened.Load())
}

func TestHeadersStayPerClient(t *testing.T) {
	srv, counter, lastHeaders := newCountingServer(t, false)
	cl := tk8s.GetFakeClient(t)
	cr := newTestInstance(t, "headers")
	cr.Spec.Client = &v1beta1.GrafanaClient{Headers: map[string]string{"X-Scope": "first"}}

	withHeader, err := NewHTTPClient(t.Context(), cl, cr)
	require.NoError(t, err)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, http.NoBody)
	require.NoError(t, err)
	req.SetBasicAuth("admin", "secret")

	resp, err := withHeader.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	assert.Equal(t, "first", lastHeaders.Load().Get("X-Scope"))
	assert.Contains(t, lastHeaders.Load().Get("User-Agent"), "grafana-operator/")
	assert.NotEmpty(t, lastHeaders.Load().Get("Authorization"))

	cr.Spec.Client.Headers = nil

	withoutHeader, err := NewHTTPClient(t.Context(), cl, cr)
	require.NoError(t, err)
	require.Same(t, wrappedTransport(t, withHeader), wrappedTransport(t, withoutHeader))
	require.NoError(t, doGet(t, withoutHeader, srv.URL))

	assert.Empty(t, lastHeaders.Load().Get("X-Scope"))
	assert.Empty(t, lastHeaders.Load().Get("Authorization"), "credentials of an earlier request must not stick to the connection")
	assert.EqualValues(t, 1, counter.opened.Load())
}

func TestTransportCacheConcurrentGet(t *testing.T) {
	cache := &transportCache{}
	cr := &v1beta1.Grafana{Namespace: "default", Name: "concurrent", UID: "uid"}

	const workers = 16

	transports := make([]*http.Transport, workers)

	var wg sync.WaitGroup
	for i := range workers {
		wg.Go(func() {
			transport, err := cache.get(cr, nil)
			assert.NoError(t, err)

			transports[i] = transport
		})
	}

	wg.Wait()

	for _, transport := range transports {
		assert.Same(t, transports[0], transport)
	}

	cache.remove(client.ObjectKeyFromObject(cr))
	assert.Empty(t, cache.entries)
}
