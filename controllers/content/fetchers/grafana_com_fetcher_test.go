package fetchers

import (
	"context"
	"strings"
	"testing"

	"github.com/grafana/grafana-operator/v5/api/v1beta1"
	"github.com/grafana/grafana-operator/v5/pkg/tk8s"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFetchDashboardFromGrafanaCom(t *testing.T) {
	cl := tk8s.GetFakeClient(t)

	dashboard := &v1beta1.GrafanaDashboard{
		Spec: v1beta1.GrafanaDashboardSpec{
			GrafanaContentSpec: v1beta1.GrafanaContentSpec{
				GrafanaCom: &v1beta1.GrafanaComContentReference{
					ID: 1860,
				},
			},
		},
		Status: v1beta1.GrafanaDashboardStatus{},
	}

	fetchedDashboard, err := FetchFromGrafanaCom(context.Background(), dashboard, cl)
	require.NoError(t, err)
	assert.NotNil(t, fetchedDashboard, "Fetched dashboard shouldn't be empty")
	assert.GreaterOrEqual(t, *dashboard.Spec.GrafanaCom.Revision, 42, "At least 42 revisions exist for dashboard 1860 as of 2024-12-22")
}

func TestLatestRevision(t *testing.T) {
	t.Run("returns highest revision", func(t *testing.T) {
		got, err := latestRevision(strings.NewReader(`{"items":[{"revision":2},{"revision":7},{"revision":3}]}`))
		require.NoError(t, err)
		assert.Equal(t, 7, got)
	})

	for name, body := range map[string]string{
		"empty items":   `{"items":[]}`,
		"missing items": `{}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := latestRevision(strings.NewReader(body))
			require.ErrorIs(t, err, errNoRevisions)
		})
	}

	t.Run("invalid json", func(t *testing.T) {
		_, err := latestRevision(strings.NewReader(`not json`))
		require.Error(t, err)
		require.NotErrorIs(t, err, errNoRevisions)
	})
}
