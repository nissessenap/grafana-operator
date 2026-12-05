package metrics

import (
	"net/http"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
)

func TestDeleteInstanceSeries(t *testing.T) {
	seed := func(namespace, name string) {
		GrafanaReconciles.WithLabelValues(namespace, name).Inc()
		GrafanaFailedReconciles.WithLabelValues(namespace, name, "deployment").Inc()
		GrafanaFailedReconciles.WithLabelValues(namespace, name, "complete").Inc()
		GrafanaAPIRequests.WithLabelValues(namespace, name, http.MethodGet, "200").Inc()
		GrafanaAPIRequests.WithLabelValues(namespace, name, http.MethodPut, "500").Inc()
	}

	labels := func(namespace, name string) prometheus.Labels {
		return prometheus.Labels{instanceNamespace: namespace, instanceName: name}
	}

	seed("ns", "deleted")
	seed("ns", "kept")
	seed("other-ns", "deleted")

	DeleteInstanceSeries("ns", "deleted")

	for _, vec := range []*prometheus.CounterVec{GrafanaReconciles, GrafanaFailedReconciles, GrafanaAPIRequests} {
		assert.Zero(t, vec.DeletePartialMatch(labels("ns", "deleted")))
	}

	for _, instance := range []prometheus.Labels{labels("ns", "kept"), labels("other-ns", "deleted")} {
		assert.Equal(t, 1, GrafanaReconciles.DeletePartialMatch(instance))
		assert.Equal(t, 2, GrafanaFailedReconciles.DeletePartialMatch(instance))
		assert.Equal(t, 2, GrafanaAPIRequests.DeletePartialMatch(instance))
	}
}

func TestDeleteContentSeries(t *testing.T) {
	seed := func(kind, namespace, name string) {
		resource := ContentResourceLabel(namespace, name)

		ContentURLRequests.WithLabelValues(kind, resource, http.MethodGet, "200").Inc()
		ContentURLRequests.WithLabelValues(kind, resource, http.MethodGet, "404").Inc()
		GrafanaComAPIRevisionRequests.WithLabelValues(kind, resource, http.MethodGet, "200").Inc()
	}

	labels := func(kind, namespace, name string) prometheus.Labels {
		return prometheus.Labels{contentKind: kind, contentResource: ContentResourceLabel(namespace, name)}
	}

	seed("GrafanaDashboard", "ns", "deleted")
	seed("GrafanaDashboard", "ns", "kept")
	seed("GrafanaLibraryPanel", "ns", "deleted")
	DashboardURLRequests.WithLabelValues("ns/deleted", http.MethodGet, "200").Inc()
	DashboardURLRequests.WithLabelValues("ns/kept", http.MethodGet, "200").Inc()

	DeleteContentSeries("GrafanaDashboard", "ns", "deleted")

	assert.Zero(t, ContentURLRequests.DeletePartialMatch(labels("GrafanaDashboard", "ns", "deleted")))
	assert.Zero(t, GrafanaComAPIRevisionRequests.DeletePartialMatch(labels("GrafanaDashboard", "ns", "deleted")))
	assert.Zero(t, DashboardURLRequests.DeletePartialMatch(prometheus.Labels{"dashboard": "ns/deleted"}))

	for _, resource := range []prometheus.Labels{
		labels("GrafanaDashboard", "ns", "kept"),
		labels("GrafanaLibraryPanel", "ns", "deleted"),
	} {
		assert.Equal(t, 2, ContentURLRequests.DeletePartialMatch(resource))
		assert.Equal(t, 1, GrafanaComAPIRevisionRequests.DeletePartialMatch(resource))
	}

	assert.Equal(t, 1, DashboardURLRequests.DeletePartialMatch(prometheus.Labels{"dashboard": "ns/kept"}))
}
