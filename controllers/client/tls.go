package client

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"fmt"
	"hash"

	"github.com/grafana/grafana-operator/v5/api/v1beta1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

var (
	DefaultTLSConfiguration  = &tls.Config{MinVersion: tls.VersionTLS12}
	InsecureTLSConfiguration = &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: true} // #nosec G402 - Linter disabled because InsecureSkipVerify is the wanted behavior for this variable
)

// tlsSettings holds the TLS inputs of a Grafana CR, a nil value means that nothing is configured.
type tlsSettings struct {
	insecureSkipVerify bool

	secret     client.ObjectKey
	hasKeyPair bool
	crt, key   []byte
	hasCA      bool
	ca         []byte
}

func loadTLSSettings(ctx context.Context, cl client.Client, cr *v1beta1.Grafana) (*tlsSettings, error) {
	var tlsConfigBlock *v1beta1.TLSConfig

	switch {
	case cr.Spec.Client != nil && cr.Spec.Client.TLS != nil:
		// prefer top level if set, fall back to deprecated field
		tlsConfigBlock = cr.Spec.Client.TLS
	case cr.Spec.External != nil && cr.Spec.External.TLS != nil:
		// fall back to external tls field if set
		tlsConfigBlock = cr.Spec.External.TLS
	default:
		// if nothing is specified, ignore tls settings
		return nil, nil
	}

	if tlsConfigBlock.InsecureSkipVerify {
		return &tlsSettings{insecureSkipVerify: true}, nil
	}

	if tlsConfigBlock.CertSecretRef == nil {
		return nil, nil
	}

	s := &tlsSettings{
		secret: client.ObjectKey{
			Name:      tlsConfigBlock.CertSecretRef.Name,
			Namespace: cr.Namespace,
		},
	}
	if tlsConfigBlock.CertSecretRef.Namespace != "" {
		s.secret.Namespace = tlsConfigBlock.CertSecretRef.Namespace
	}

	secret := &corev1.Secret{}

	err := cl.Get(ctx, s.secret, secret)
	if err != nil {
		return nil, err
	}

	if secret.Data == nil {
		return nil, fmt.Errorf("empty credential secret: %v", s.secret)
	}

	crt, crtPresent := secret.Data["tls.crt"]
	key, keyPresent := secret.Data["tls.key"]

	if crtPresent != keyPresent {
		return nil, fmt.Errorf("invalid secret %v. tls.crt and tls.key needs to be present together when one of them is declared", s.secret)
	}

	s.hasKeyPair, s.crt, s.key = crtPresent, crt, key
	s.ca, s.hasCA = secret.Data["ca.crt"]

	return s, nil
}

// config builds the stdlib tls.Config, nil when nothing is configured.
func (s *tlsSettings) config() (*tls.Config, error) {
	if s == nil {
		return nil, nil
	}

	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}

	if s.insecureSkipVerify {
		tlsConfig.InsecureSkipVerify = true // #nosec G402 - explicitly requested through the Grafana CR
		return tlsConfig, nil
	}

	if s.hasKeyPair {
		loadedCrt, err := tls.X509KeyPair(s.crt, s.key)
		if err != nil {
			return nil, fmt.Errorf("certificate from secret %v cannot be parsed : %w", s.secret, err)
		}

		tlsConfig.Certificates = []tls.Certificate{loadedCrt}
	}

	if s.hasCA {
		caCertPool := x509.NewCertPool()
		if !caCertPool.AppendCertsFromPEM(s.ca) {
			return nil, fmt.Errorf("failed to add ca.crt from the secret %v", s.secret)
		}

		tlsConfig.RootCAs = caCertPool
	}

	return tlsConfig, nil
}

// restConfig is required as client-go doesn't use the stdlib tls.Config
func (s *tlsSettings) restConfig() rest.TLSClientConfig {
	switch {
	case s == nil:
		return rest.TLSClientConfig{}
	case s.insecureSkipVerify:
		return rest.TLSClientConfig{Insecure: true}
	}

	cfg := rest.TLSClientConfig{}
	if s.hasKeyPair {
		cfg.CertData = s.crt
		cfg.KeyData = s.key
	}

	if s.hasCA {
		cfg.CAData = s.ca
	}

	return cfg
}

// writeTo feeds everything that influences the resulting TLS configuration into h.
func (s *tlsSettings) writeTo(h hash.Hash) {
	if s == nil {
		h.Write([]byte{0})
		return
	}

	flag := func(b bool) byte {
		if b {
			return 1
		}

		return 0
	}

	h.Write([]byte{1, flag(s.insecureSkipVerify), flag(s.hasKeyPair), flag(s.hasCA)})

	// Length prefixes keep adjacent fields from being ambiguous.
	for _, field := range [][]byte{s.crt, s.key, s.ca} {
		h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(field))))
		h.Write(field)
	}
}
