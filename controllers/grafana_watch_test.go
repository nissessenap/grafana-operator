package controllers

import (
	"context"
	"time"

	"github.com/grafana/grafana-operator/v5/api/v1beta1"
	"github.com/grafana/grafana-operator/v5/pkg/tk8s"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	. "github.com/onsi/ginkgo/v2"
)

var _ = Describe("Grafana watch: resources waiting for an instance", Ordered, func() {
	const (
		namespace = "grafana-watch"

		// Far below DefaultReSyncPeriod, so only the Grafana watch can satisfy it
		syncTimeout = 15 * time.Second
		tick        = 100 * time.Millisecond
	)

	var (
		stopManager context.CancelFunc
		managerDone chan error
	)

	BeforeAll(func() {
		t := GinkgoT()

		err := cl.Create(testCtx, &corev1.Namespace{Name: namespace})
		require.NoError(t, err)

		// Scoped to its own namespace to leave the CRs of other specs alone
		mgr, err := ctrl.NewManager(testEnv.Config, ctrl.Options{
			Scheme:  scheme.Scheme,
			Metrics: metricsserver.Options{BindAddress: "0"},
			Cache:   cache.Options{DefaultNamespaces: map[string]cache.Config{namespace: {}}},
		})
		require.NoError(t, err)

		var ctx context.Context

		ctx, stopManager = context.WithCancel(testCtx)

		err = (&GrafanaFolderReconciler{Client: mgr.GetClient(), Scheme: mgr.GetScheme()}).SetupWithManager(mgr)
		require.NoError(t, err)

		err = (&GrafanaMuteTimingReconciler{Client: mgr.GetClient(), Scheme: mgr.GetScheme()}).SetupWithManager(mgr)
		require.NoError(t, err)

		err = (&GrafanaContactPointReconciler{Client: mgr.GetClient(), Scheme: mgr.GetScheme()}).SetupWithManager(ctx, mgr)
		require.NoError(t, err)

		managerDone = make(chan error, 1)

		go func() {
			managerDone <- mgr.Start(ctx)
		}()
	})

	AfterAll(func() {
		stopManager()
		require.NoError(GinkgoT(), <-managerDone)
	})

	newGrafana := func(name string, labels map[string]string) *v1beta1.Grafana {
		return &v1beta1.Grafana{
			Namespace: namespace,
			Name:      name,
			Labels:    labels,
			Spec:      *externalGrafanaCr.Spec.DeepCopy(),
		}
	}

	markReady := func(instance *v1beta1.Grafana) {
		GinkgoHelper()

		r := GrafanaReconciler{Client: cl, Scheme: cl.Scheme()}
		_, err := r.Reconcile(testCtx, tk8s.GetRequest(GinkgoT(), instance))
		require.NoError(GinkgoT(), err)
	}

	// One resource per way of wiring the watch: sole watch, and next to Secret/ConfigMap watches
	newResources := func(name string, selector map[string]string) map[v1beta1.CommonResource]string {
		meta := metav1.ObjectMeta{Namespace: namespace, Name: name}
		common := v1beta1.GrafanaCommonSpec{
			InstanceSelector: &metav1.LabelSelector{MatchLabels: selector},
		}

		return map[v1beta1.CommonResource]string{
			&v1beta1.GrafanaFolder{
				ObjectMeta: meta,
				Spec:       v1beta1.GrafanaFolderSpec{GrafanaCommonSpec: common, CustomUID: name},
			}: conditionFolderSynchronized,
			&v1beta1.GrafanaMuteTiming{
				ObjectMeta: meta,
				Spec: v1beta1.GrafanaMuteTimingSpec{
					GrafanaCommonSpec: common,
					Name:              name,
					TimeIntervals:     []*v1beta1.TimeInterval{{Weekdays: []string{"sunday"}}},
				},
			}: conditionMuteTimingSynchronized,
			&v1beta1.GrafanaContactPoint{
				ObjectMeta: meta,
				Spec: v1beta1.GrafanaContactPointSpec{
					GrafanaCommonSpec: common,
					Name:              name,
					Receivers: []v1beta1.ContactPointReceiver{{
						Type:     "email",
						Settings: &apiextensionsv1.JSON{Raw: []byte(`{"addresses": "noreply@example.com"}`)},
					}},
				},
			}: conditionContactPointSynchronized,
		}
	}

	createAndAwaitNoMatch := func(resources map[v1beta1.CommonResource]string) {
		GinkgoHelper()

		t := GinkgoT()

		for cr := range resources {
			require.NoError(t, cl.Create(testCtx, cr))
		}

		awaitCondition(resources, func(string) metav1.Condition {
			return metav1.Condition{Type: conditionNoMatchingInstance, Reason: conditionReasonEmptyAPIReply}
		}, syncTimeout, tick)
	}

	awaitSynchronized := func(resources map[v1beta1.CommonResource]string) {
		GinkgoHelper()

		awaitCondition(resources, func(conditionType string) metav1.Condition {
			return metav1.Condition{Type: conditionType, Reason: conditionReasonApplySuccessful}
		}, syncTimeout, tick)
	}

	cleanup := func(instance *v1beta1.Grafana, resources map[v1beta1.CommonResource]string) {
		GinkgoHelper()

		t := GinkgoT()

		for cr := range resources {
			require.NoError(t, cl.Delete(testCtx, cr))
		}

		// The controllers remove the resources from Grafana before releasing the finalizer
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			for cr := range resources {
				err := cl.Get(testCtx, client.ObjectKeyFromObject(cr), cr)
				assert.NoError(c, client.IgnoreNotFound(err))
				assert.Error(c, err, "%T still exists", cr)
			}
		}, syncTimeout, tick)

		require.NoError(t, cl.Delete(testCtx, instance))
	}

	It("synchronizes them when the instance becomes ready", func() {
		labels := map[string]string{"grafana-watch": "ready"}
		instance := newGrafana("becomes-ready", labels)
		require.NoError(GinkgoT(), cl.Create(testCtx, instance))

		resources := newResources("watch-ready", labels)
		createAndAwaitNoMatch(resources)

		markReady(instance)

		awaitSynchronized(resources)
		cleanup(instance, resources)
	})

	It("synchronizes them when a ready instance gets the matching label", func() {
		t := GinkgoT()

		instance := newGrafana("gets-label", map[string]string{"grafana-watch": "unrelated"})
		require.NoError(t, cl.Create(testCtx, instance))
		markReady(instance)

		labels := map[string]string{"grafana-watch": "relabel"}
		resources := newResources("watch-relabel", labels)
		createAndAwaitNoMatch(resources)

		require.NoError(t, cl.Get(testCtx, client.ObjectKeyFromObject(instance), instance))

		patch := client.MergeFrom(instance.DeepCopy())
		instance.Labels = labels
		require.NoError(t, cl.Patch(testCtx, instance, patch))

		awaitSynchronized(resources)
		cleanup(instance, resources)
	})

	It("leaves them waiting when an unrelated instance becomes ready", func() {
		t := GinkgoT()

		instance := newGrafana("unrelated", map[string]string{"grafana-watch": "unrelated"})
		require.NoError(t, cl.Create(testCtx, instance))

		resources := newResources("watch-unmatched", map[string]string{"grafana-watch": "unmatched"})
		createAndAwaitNoMatch(resources)

		lastResync := map[v1beta1.CommonResource]metav1.Time{}

		for cr := range resources {
			lastResync[cr] = cr.CommonStatus().LastResync
		}

		// LastResync has a resolution of one second
		time.Sleep(time.Second)
		markReady(instance)

		// The watch enqueues every resource, the reconciler decides the instance is not theirs
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			for cr := range resources {
				require.NoError(c, cl.Get(testCtx, client.ObjectKeyFromObject(cr), cr))
				assert.True(c, cr.CommonStatus().LastResync.After(lastResync[cr].Time), "%T was not reconciled again", cr)
				assert.True(c, tk8s.HasCondition(t, cr, metav1.Condition{Type: conditionNoMatchingInstance, Reason: conditionReasonEmptyAPIReply}))
			}
		}, syncTimeout, tick)

		cleanup(instance, resources)
	})
})

func awaitCondition(resources map[v1beta1.CommonResource]string, want func(conditionType string) metav1.Condition, timeout, tick time.Duration) {
	GinkgoHelper()

	t := GinkgoT()

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		for cr, conditionType := range resources {
			require.NoError(c, cl.Get(testCtx, client.ObjectKeyFromObject(cr), cr))

			condition := want(conditionType)
			assert.True(c, tk8s.HasCondition(t, cr, condition), "%T misses condition %s/%s", cr, condition.Type, condition.Reason)
		}
	}, timeout, tick)
}
