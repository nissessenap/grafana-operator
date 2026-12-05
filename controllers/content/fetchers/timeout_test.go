package fetchers

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/grafana/grafana-operator/v5/api/v1beta1"
	"github.com/grafana/grafana-operator/v5/pkg/tk8s"
)

// A fetch that ignored the deadline would hang until the test binary's own timeout, so the
// bound only has to be far above remoteFetchTimeout and far below that.
const hangingFetchBound = 10 * time.Second

func shortenRemoteFetchTimeout(t *testing.T) {
	t.Helper()

	previous := remoteFetchTimeout
	remoteFetchTimeout = 100 * time.Millisecond

	t.Cleanup(func() {
		remoteFetchTimeout = previous
	})
}

// newHangingServer serves every request with handler and then holds the connection open until
// the client gives up.
func newHangingServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if handler != nil {
			handler(w, req)
		}

		<-req.Context().Done()
	}))
	t.Cleanup(ts.Close)

	return ts
}

func urlDashboard(url string) *v1beta1.GrafanaDashboard {
	return &v1beta1.GrafanaDashboard{
		Spec: v1beta1.GrafanaDashboardSpec{
			GrafanaContentSpec: v1beta1.GrafanaContentSpec{
				URL: url,
			},
		},
	}
}

func requireDeadlineExceeded(t *testing.T, fetch func() error) {
	t.Helper()

	start := time.Now()
	err := fetch()

	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Less(t, time.Since(start), hangingFetchBound)
}

func TestRemoteFetchTimeout(t *testing.T) {
	shortenRemoteFetchTimeout(t)

	cl := tk8s.GetFakeClient(t)

	t.Run("url that never answers", func(t *testing.T) {
		ts := newHangingServer(t, nil)

		requireDeadlineExceeded(t, func() error {
			_, err := FetchFromURL(t.Context(), urlDashboard(ts.URL), cl, nil)
			return err
		})
	})

	t.Run("url that stalls in the middle of the body", func(t *testing.T) {
		ts := newHangingServer(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"title":`)
			assert.NoError(t, http.NewResponseController(w).Flush())
		})

		requireDeadlineExceeded(t, func() error {
			_, err := FetchFromURL(t.Context(), urlDashboard(ts.URL), cl, nil)
			return err
		})
	})

	t.Run("oci registry that never answers", func(t *testing.T) {
		ts := newHangingServer(t, nil)
		ref := strings.TrimPrefix(ts.URL, "http://") + "/dashboards/hanging:v1"

		requireDeadlineExceeded(t, func() error {
			_, err := FetchFromOCI(t.Context(), ociDashboard(ref, "dashboard.json", nil), cl)
			return err
		})
	})

	t.Run("caller cancellation is not masked by the timeout", func(t *testing.T) {
		ts := newHangingServer(t, nil)

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		_, err := FetchFromURL(ctx, urlDashboard(ts.URL), cl, nil)
		require.ErrorIs(t, err, context.Canceled)
	})
}
