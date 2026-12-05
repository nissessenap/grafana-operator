package client

import (
	"crypto/sha256"
	"maps"
	"net/http"
	"sync"
	"time"

	"github.com/grafana/grafana-operator/v5/api/v1beta1"
	"k8s.io/apimachinery/pkg/types"
)

const (
	// Upper bound of idle connections kept per Grafana instance.
	instanceMaxIdleConns = 8
	// Kept below the idle timeout of common load balancers so that they rarely close a connection first.
	instanceIdleConnTimeout = 30 * time.Second
	// Transports unused for this long are dropped, covering instances whose deletion was not observed.
	instanceTransportMaxUnused = 20 * instanceIdleConnTimeout
)

var instanceTransports = &transportCache{}

type transportFingerprint [sha256.Size]byte

type cachedTransport struct {
	fingerprint transportFingerprint
	transport   *http.Transport
	lastUsed    time.Time
}

// transportCache holds one http.Transport per Grafana instance, allowing connections to be reused across reconciles.
// A transport carries the TLS trust and client certificate of its instance and is never handed out for another one.
// Credentials are not stored, they are added to each request by the caller.
type transportCache struct {
	mu      sync.Mutex
	entries map[types.NamespacedName]cachedTransport
}

// get returns the transport of the instance.
// The transport is replaced when the instance is recreated or when its proxy or TLS inputs changed.
func (c *transportCache) get(cr *v1beta1.Grafana, tlsSettings *tlsSettings) (*http.Transport, error) {
	useProxy := cr.IsExternal()
	key := types.NamespacedName{Namespace: cr.Namespace, Name: cr.Name}
	fingerprint := fingerprintTransport(cr.UID, useProxy, tlsSettings)

	c.mu.Lock()
	defer c.mu.Unlock()

	entry, found := c.entries[key]
	if found && entry.fingerprint == fingerprint {
		entry.lastUsed = time.Now()
		c.entries[key] = entry

		return entry.transport, nil
	}

	tlsConfig, err := tlsSettings.config()
	if err != nil {
		return nil, err
	}

	transport := http.DefaultTransport.(*http.Transport).Clone() //nolint:errcheck
	transport.MaxIdleConns = instanceMaxIdleConns
	transport.MaxIdleConnsPerHost = instanceMaxIdleConns
	transport.IdleConnTimeout = instanceIdleConnTimeout
	transport.TLSClientConfig = tlsConfig

	if !useProxy {
		transport.Proxy = nil
	}

	if found {
		// Connections still in use are closed when their request finishes.
		// A caller still holding the old client is bounded by IdleConnTimeout.
		entry.transport.CloseIdleConnections()
	}

	if c.entries == nil {
		c.entries = make(map[types.NamespacedName]cachedTransport)
	}

	now := time.Now()

	maps.DeleteFunc(c.entries, func(_ types.NamespacedName, unused cachedTransport) bool {
		if now.Sub(unused.lastUsed) < instanceTransportMaxUnused {
			return false
		}

		unused.transport.CloseIdleConnections()

		return true
	})

	c.entries[key] = cachedTransport{fingerprint: fingerprint, transport: transport, lastUsed: now}

	return transport, nil
}

func (c *transportCache) remove(key types.NamespacedName) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if entry, found := c.entries[key]; found {
		entry.transport.CloseIdleConnections()
		delete(c.entries, key)
	}
}

// ForgetInstance releases the connections kept for a Grafana instance, to be called when the instance is deleted.
func ForgetInstance(key types.NamespacedName) {
	instanceTransports.remove(key)
}

func fingerprintTransport(uid types.UID, useProxy bool, tlsSettings *tlsSettings) transportFingerprint {
	h := sha256.New()

	// A UID never contains a NUL byte.
	h.Write([]byte(uid))

	if useProxy {
		h.Write([]byte{0, 1})
	} else {
		h.Write([]byte{0, 0})
	}

	tlsSettings.writeTo(h)

	return transportFingerprint(h.Sum(nil))
}
