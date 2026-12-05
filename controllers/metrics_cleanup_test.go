package controllers

import (
	"maps"
	"net/http"
	"testing"

	"github.com/grafana/grafana-operator/v5/api/v1beta1"
	"github.com/grafana/grafana-operator/v5/controllers/metrics"
	"github.com/grafana/grafana-operator/v5/pkg/tk8s"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

func TestReconcileDropsMetricSeriesOfDeletedResource(t *testing.T) {
	req := ctrl.Request{Namespace: "metrics-cleanup", Name: "deleted"}
	resource := metrics.ContentResourceLabel(req.Namespace, req.Name)

	tests := []struct {
		name       string
		reconciler func(client.Client) reconcile.Reconciler
		vec        *prometheus.CounterVec
		labels     prometheus.Labels
	}{
		{
			name: "Grafana",
			reconciler: func(cl client.Client) reconcile.Reconciler {
				return &GrafanaReconciler{Client: cl, Scheme: cl.Scheme()}
			},
			vec:    metrics.GrafanaAPIRequests,
			labels: prometheus.Labels{"instance_namespace": req.Namespace, "instance_name": req.Name},
		},
		{
			name: "GrafanaDashboard",
			reconciler: func(cl client.Client) reconcile.Reconciler {
				return &GrafanaDashboardReconciler{Client: cl, Scheme: cl.Scheme()}
			},
			vec:    metrics.ContentURLRequests,
			labels: prometheus.Labels{"kind": "GrafanaDashboard", "resource": resource},
		},
		{
			name: "GrafanaLibraryPanel",
			reconciler: func(cl client.Client) reconcile.Reconciler {
				return &GrafanaLibraryPanelReconciler{Client: cl, Scheme: cl.Scheme()}
			},
			vec:    metrics.ContentURLRequests,
			labels: prometheus.Labels{"kind": "GrafanaLibraryPanel", "resource": resource},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cl := tk8s.GetFakeClient(t)
			require.NoError(t, v1beta1.AddToScheme(cl.Scheme()))

			full := prometheus.Labels{"method": http.MethodGet, "status": "200"}
			maps.Copy(full, tt.labels)

			tt.vec.With(full).Inc()

			_, err := tt.reconciler(cl).Reconcile(t.Context(), req)
			require.NoError(t, err)

			assert.Zero(t, tt.vec.DeletePartialMatch(tt.labels), "series should be gone once the resource is")
		})
	}
}
