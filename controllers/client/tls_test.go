package client

import (
	"crypto/sha256"
	"testing"

	"github.com/grafana/grafana-operator/v5/api/v1beta1"
	"github.com/grafana/grafana-operator/v5/pkg/tk8s"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/rest"
)

func TestLoadTLSSettings(t *testing.T) {
	cert, key := newSelfSignedPEM(t)

	cl := tk8s.GetFakeClient(t,
		newCertSecret("default", "tls", map[string][]byte{"ca.crt": cert, "tls.crt": cert, "tls.key": key}),
		newCertSecret("other", "tls", map[string][]byte{"ca.crt": cert}),
	)

	secretRef := func(namespace string) *v1beta1.TLSConfig {
		return &v1beta1.TLSConfig{CertSecretRef: &corev1.SecretReference{Name: "tls", Namespace: namespace}}
	}

	tests := []struct {
		name     string
		spec     v1beta1.GrafanaSpec
		wantRest rest.TLSClientConfig
		wantNil  bool
	}{
		{
			name:    "nothing configured",
			wantNil: true,
		},
		{
			name:    "neither insecureSkipVerify nor certSecretRef",
			spec:    v1beta1.GrafanaSpec{Client: &v1beta1.GrafanaClient{TLS: &v1beta1.TLSConfig{}}},
			wantNil: true,
		},
		{
			name:     "insecureSkipVerify",
			spec:     v1beta1.GrafanaSpec{Client: &v1beta1.GrafanaClient{TLS: &v1beta1.TLSConfig{InsecureSkipVerify: true}}},
			wantRest: rest.TLSClientConfig{Insecure: true},
		},
		{
			name:     "secret in the namespace of the instance",
			spec:     v1beta1.GrafanaSpec{Client: &v1beta1.GrafanaClient{TLS: secretRef("")}},
			wantRest: rest.TLSClientConfig{CAData: cert, CertData: cert, KeyData: key},
		},
		{
			name:     "secret in another namespace through the deprecated external field",
			spec:     v1beta1.GrafanaSpec{External: &v1beta1.External{TLS: secretRef("other")}},
			wantRest: rest.TLSClientConfig{CAData: cert},
		},
		{
			name: "client tls is preferred over external tls",
			spec: v1beta1.GrafanaSpec{
				Client:   &v1beta1.GrafanaClient{TLS: secretRef("other")},
				External: &v1beta1.External{TLS: &v1beta1.TLSConfig{InsecureSkipVerify: true}},
			},
			wantRest: rest.TLSClientConfig{CAData: cert},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cr := &v1beta1.Grafana{Namespace: "default", Name: "grafana", Spec: tt.spec}

			settings, err := loadTLSSettings(t.Context(), cl, cr)
			require.NoError(t, err)

			assert.Equal(t, tt.wantRest, settings.restConfig())

			tlsConfig, err := settings.config()
			require.NoError(t, err)

			if tt.wantNil {
				assert.Nil(t, settings)
				assert.Nil(t, tlsConfig)

				return
			}

			assert.Equal(t, tt.wantRest.Insecure, tlsConfig.InsecureSkipVerify)
			assert.Equal(t, tt.wantRest.CAData != nil, tlsConfig.RootCAs != nil)
			assert.Len(t, tlsConfig.Certificates, min(len(tt.wantRest.CertData), 1))
		})
	}
}

func TestTLSSettingsFingerprint(t *testing.T) {
	fingerprint := func(s *tlsSettings) [sha256.Size]byte {
		h := sha256.New()
		s.writeTo(h)

		return [sha256.Size]byte(h.Sum(nil))
	}

	variants := map[string]*tlsSettings{
		"unset":             nil,
		"empty":             {},
		"insecure":          {insecureSkipVerify: true},
		"ca":                {hasCA: true, ca: []byte("ab")},
		"other ca":          {hasCA: true, ca: []byte("ac")},
		"empty ca":          {hasCA: true},
		"key pair":          {hasKeyPair: true, crt: []byte("a"), key: []byte("b")},
		"shifted key pair":  {hasKeyPair: true, crt: []byte("ab")},
		"key pair and ca":   {hasKeyPair: true, crt: []byte("a"), key: []byte("b"), hasCA: true, ca: []byte("c")},
		"key pair other ca": {hasKeyPair: true, crt: []byte("a"), key: []byte("b"), hasCA: true, ca: []byte("d")},
	}

	seen := map[[sha256.Size]byte]string{}

	for name, settings := range variants {
		sum := fingerprint(settings)
		assert.Equal(t, sum, fingerprint(settings), "fingerprint of %q is not stable", name)

		if other, found := seen[sum]; found {
			assert.Failf(t, "fingerprint collision", "%q and %q", name, other)
		}

		seen[sum] = name
	}
}
