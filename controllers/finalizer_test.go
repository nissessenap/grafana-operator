/*
Copyright 2022.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controllers

import (
	"errors"
	"fmt"

	"github.com/grafana/grafana-openapi-client-go/client/dashboards"
	"github.com/grafana/grafana-operator/v5/api/v1beta1"
	grafanaclient "github.com/grafana/grafana-operator/v5/controllers/client"
	"github.com/grafana/grafana-operator/v5/pkg/tk8s"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	. "github.com/onsi/ginkgo/v2"
)

var _ = Describe("Finalizer while the matching Grafana is not ready", Ordered, func() {
	t := GinkgoT()

	const uid = "finalizer-unready"

	selector := &metav1.LabelSelector{
		MatchLabels: map[string]string{"finalizer-unready": "test"},
	}

	// Also matches a second instance that is always ready
	partialSelector := &metav1.LabelSelector{
		MatchLabels: map[string]string{"finalizer-partial": "test"},
	}

	var grafana, readyGrafana *v1beta1.Grafana

	setStage := func(stage v1beta1.OperatorStageName, status v1beta1.OperatorStageStatus) {
		GinkgoHelper()

		err := cl.Get(testCtx, client.ObjectKeyFromObject(grafana), grafana)
		require.NoError(t, err)

		grafana.Status.Stage = stage
		grafana.Status.StageStatus = status

		err = cl.Status().Update(testCtx, grafana)
		require.NoError(t, err)
	}

	setUnready := func() {
		GinkgoHelper()
		setStage(v1beta1.OperatorStageDeployment, v1beta1.OperatorStageResultFailed)
	}

	setReady := func() {
		GinkgoHelper()
		setStage(v1beta1.OperatorStageComplete, v1beta1.OperatorStageResultSuccess)
	}

	BeforeAll(func() {
		grafana = &v1beta1.Grafana{
			Namespace: "default",
			Name:      "finalizer-unready",
			Labels:    map[string]string{"finalizer-unready": "test", "finalizer-partial": "test"},
			Spec:      *externalGrafanaCr.Spec.DeepCopy(),
		}

		readyGrafana = &v1beta1.Grafana{
			Namespace: "default",
			Name:      "finalizer-ready",
			Labels:    partialSelector.MatchLabels,
			Spec:      *externalGrafanaCr.Spec.DeepCopy(),
		}

		for _, instance := range []*v1beta1.Grafana{grafana, readyGrafana} {
			err := cl.Create(testCtx, instance)
			require.NoError(t, err)

			instance.Status = *externalGrafanaCr.Status.DeepCopy()

			err = cl.Status().Update(testCtx, instance)
			require.NoError(t, err)
		}
	})

	// Other specs count the ready instances in the cluster
	AfterAll(func() {
		for _, instance := range []*v1beta1.Grafana{grafana, readyGrafana} {
			err := cl.Delete(testCtx, instance)
			require.NoError(t, err)
		}
	})

	It("keeps the finalizer and cleans up once the instance is ready again", func() {
		gClient, err := grafanaclient.NewGeneratedGrafanaClient(testCtx, cl, grafana)
		require.NoError(t, err)

		cr := &v1beta1.GrafanaDashboard{
			Namespace: "default",
			Name:      "finalizer-unready",
			Spec: v1beta1.GrafanaDashboardSpec{
				GrafanaCommonSpec:  v1beta1.GrafanaCommonSpec{InstanceSelector: selector},
				GrafanaContentSpec: v1beta1.GrafanaContentSpec{JSON: `{"title": "Finalizer", "uid": "` + uid + `", "links": []}`},
			},
		}

		r := &GrafanaDashboardReconciler{Client: cl, Scheme: cl.Scheme()}
		req := tk8s.GetRequest(t, cr)

		err = cl.Create(testCtx, cr)
		require.NoError(t, err)

		_, err = r.Reconcile(testCtx, req)
		require.NoError(t, err)

		err = cl.Get(testCtx, req.NamespacedName, cr)
		require.NoError(t, err)
		require.Contains(t, cr.Finalizers, grafanaFinalizer)

		setUnready()

		_, err = r.Reconcile(testCtx, req)
		require.ErrorIs(t, err, ErrInstancesNotReady)

		err = cl.Get(testCtx, req.NamespacedName, cr)
		require.NoError(t, err)
		require.Contains(t, cr.Finalizers, grafanaFinalizer)
		assert.True(t, tk8s.HasCondition(t, cr, metav1.Condition{
			Type:   conditionNoMatchingInstance,
			Reason: conditionReasonInstancesNotReady,
		}))

		err = cl.Delete(testCtx, cr)
		require.NoError(t, err)

		_, err = r.Reconcile(testCtx, req)
		require.ErrorIs(t, err, ErrInstancesNotReady)

		err = cl.Get(testCtx, req.NamespacedName, cr)
		require.NoError(t, err)

		_, err = gClient.Dashboards.GetDashboardByUID(uid) //nolint:errcheck
		require.NoError(t, err)

		setReady()

		_, err = r.Reconcile(testCtx, req)
		require.NoError(t, err)

		err = cl.Get(testCtx, req.NamespacedName, cr)
		require.True(t, apierrors.IsNotFound(err))

		_, err = gClient.Dashboards.GetDashboardByUID(uid) //nolint:errcheck
		require.True(t, IsErrorType[*dashboards.GetDashboardByUIDNotFound](err))
	})

	It("does not add the finalizer to a resource that was never applied", func() {
		setUnready()
		DeferCleanup(setReady)

		cr := &v1beta1.GrafanaDashboard{
			Namespace: "default",
			Name:      "finalizer-never-applied",
			Spec: v1beta1.GrafanaDashboardSpec{
				GrafanaCommonSpec:  v1beta1.GrafanaCommonSpec{InstanceSelector: selector},
				GrafanaContentSpec: v1beta1.GrafanaContentSpec{JSON: `{"title": "Never applied", "links": []}`},
			},
		}

		r := &GrafanaDashboardReconciler{Client: cl, Scheme: cl.Scheme()}
		req := tk8s.GetRequest(t, cr)

		err := cl.Create(testCtx, cr)
		require.NoError(t, err)

		_, err = r.Reconcile(testCtx, req)
		require.ErrorIs(t, err, ErrInstancesNotReady)

		err = cl.Get(testCtx, req.NamespacedName, cr)
		require.NoError(t, err)
		require.Empty(t, cr.Finalizers)

		err = cl.Delete(testCtx, cr)
		require.NoError(t, err)

		err = cl.Get(testCtx, req.NamespacedName, cr)
		require.True(t, apierrors.IsNotFound(err))
	})

	It("reconciles with the ready instances, but waits for all of them to finalize", func() {
		setUnready()
		DeferCleanup(setReady)

		cr := &v1beta1.GrafanaDashboard{
			Namespace: "default",
			Name:      "finalizer-partial",
			Spec: v1beta1.GrafanaDashboardSpec{
				GrafanaCommonSpec: v1beta1.GrafanaCommonSpec{InstanceSelector: partialSelector},
			},
		}

		instances, err := GetScopedMatchingInstances(testCtx, cl, cr)
		require.NoError(t, err)
		require.Len(t, instances, 1)
		assert.Equal(t, readyGrafana.Name, instances[0].Name)

		instances, err = getScopedMatchingInstancesForFinalize(testCtx, cl, cr)
		require.ErrorIs(t, err, ErrInstancesNotReady)
		assert.Empty(t, instances)

		setReady()

		instances, err = getScopedMatchingInstancesForFinalize(testCtx, cl, cr)
		require.NoError(t, err)
		assert.Len(t, instances, 2)
	})

	It("finalizes when no instance matches", func() {
		cr := &v1beta1.GrafanaDashboard{
			ObjectMeta: objectMetaNoMatchingInstances,
			Spec: v1beta1.GrafanaDashboardSpec{
				GrafanaCommonSpec: commonSpecNoMatchingInstances,
			},
		}

		instances, err := getScopedMatchingInstancesForFinalize(testCtx, cl, cr)
		require.NoError(t, err)
		assert.Empty(t, instances)
	})

	Context("every finalizer retries", func() {
		meta := metav1.ObjectMeta{Namespace: "default", Name: "finalizer-retry"}
		common := v1beta1.GrafanaCommonSpec{InstanceSelector: selector}

		tests := []struct {
			name     string
			finalize func() error
		}{
			{"AlertRuleGroup", func() error {
				r := &GrafanaAlertRuleGroupReconciler{Client: cl, Scheme: cl.Scheme()}
				return r.finalize(testCtx, &v1beta1.GrafanaAlertRuleGroup{ObjectMeta: meta, Spec: v1beta1.GrafanaAlertRuleGroupSpec{GrafanaCommonSpec: common}})
			}},
			{"ContactPoint", func() error {
				r := &GrafanaContactPointReconciler{Client: cl, Scheme: cl.Scheme()}
				return r.finalize(testCtx, &v1beta1.GrafanaContactPoint{ObjectMeta: meta, Spec: v1beta1.GrafanaContactPointSpec{GrafanaCommonSpec: common}})
			}},
			{"Dashboard", func() error {
				r := &GrafanaDashboardReconciler{Client: cl, Scheme: cl.Scheme()}
				return r.finalize(testCtx, &v1beta1.GrafanaDashboard{ObjectMeta: meta, Spec: v1beta1.GrafanaDashboardSpec{GrafanaCommonSpec: common}})
			}},
			{"Datasource", func() error {
				r := &GrafanaDatasourceReconciler{Client: cl, Scheme: cl.Scheme()}
				return r.finalize(testCtx, &v1beta1.GrafanaDatasource{ObjectMeta: meta, Spec: v1beta1.GrafanaDatasourceSpec{GrafanaCommonSpec: common}})
			}},
			{"Folder", func() error {
				r := &GrafanaFolderReconciler{Client: cl, Scheme: cl.Scheme()}
				return r.finalize(testCtx, &v1beta1.GrafanaFolder{ObjectMeta: meta, Spec: v1beta1.GrafanaFolderSpec{GrafanaCommonSpec: common}})
			}},
			{"Folder (generic)", func() error {
				r := NewGenericFolderReconciler(cl, nil)
				return r.finalize(testCtx, &v1beta1.GrafanaFolder{ObjectMeta: meta, Spec: v1beta1.GrafanaFolderSpec{GrafanaCommonSpec: common}})
			}},
			{"LibraryPanel", func() error {
				r := &GrafanaLibraryPanelReconciler{Client: cl, Scheme: cl.Scheme()}
				return r.finalize(testCtx, &v1beta1.GrafanaLibraryPanel{ObjectMeta: meta, Spec: v1beta1.GrafanaLibraryPanelSpec{GrafanaCommonSpec: common}})
			}},
			{"Manifest", func() error {
				r := &GrafanaManifestReconciler{Client: cl, Scheme: cl.Scheme()}
				return r.finalize(testCtx, &v1beta1.GrafanaManifest{ObjectMeta: meta, Spec: v1beta1.GrafanaManifestSpec{GrafanaCommonSpec: common}})
			}},
			{"MuteTiming", func() error {
				r := &GrafanaMuteTimingReconciler{Client: cl, Scheme: cl.Scheme()}
				return r.finalize(testCtx, &v1beta1.GrafanaMuteTiming{ObjectMeta: meta, Spec: v1beta1.GrafanaMuteTimingSpec{GrafanaCommonSpec: common}})
			}},
			{"NotificationPolicy", func() error {
				r := &GrafanaNotificationPolicyReconciler{Client: cl, Scheme: cl.Scheme()}
				return r.finalize(testCtx, &v1beta1.GrafanaNotificationPolicy{ObjectMeta: meta, Spec: v1beta1.GrafanaNotificationPolicySpec{GrafanaCommonSpec: common}})
			}},
			{"NotificationTemplate", func() error {
				r := &GrafanaNotificationTemplateReconciler{Client: cl, Scheme: cl.Scheme()}
				return r.finalize(testCtx, &v1beta1.GrafanaNotificationTemplate{ObjectMeta: meta, Spec: v1beta1.GrafanaNotificationTemplateSpec{GrafanaCommonSpec: common}})
			}},
			{"ServiceAccount", func() error {
				r := &GrafanaServiceAccountReconciler{Client: cl, Scheme: cl.Scheme()}

				return r.finalize(testCtx, &v1beta1.GrafanaServiceAccount{
					ObjectMeta: meta,
					Spec:       v1beta1.GrafanaServiceAccountSpec{InstanceName: grafana.Name},
					Status:     v1beta1.GrafanaServiceAccountStatus{Account: &v1beta1.GrafanaServiceAccountInfo{}},
				})
			}},
			{"Silence", func() error {
				r := &GrafanaSilenceReconciler{Client: cl, Scheme: cl.Scheme()}
				return r.finalize(testCtx, &v1beta1.GrafanaSilence{ObjectMeta: meta, Spec: v1beta1.GrafanaSilenceSpec{GrafanaCommonSpec: common}})
			}},
		}

		BeforeAll(setUnready)
		AfterAll(setReady)

		for _, tt := range tests {
			It(tt.name, func() {
				require.ErrorIs(t, tt.finalize(), ErrInstancesNotReady)
			})
		}
	})

	It("finalizes a service account when its instance no longer exists", func() {
		r := &GrafanaServiceAccountReconciler{Client: cl, Scheme: cl.Scheme()}

		err := r.finalize(testCtx, &v1beta1.GrafanaServiceAccount{
			Namespace: "default",
			Name:      "finalizer-no-instance",
			Spec:      v1beta1.GrafanaServiceAccountSpec{InstanceName: "does-not-exist"},
			Status:    v1beta1.GrafanaServiceAccountStatus{Account: &v1beta1.GrafanaServiceAccountInfo{}},
		})
		require.NoError(t, err)
	})
})

var _ = Describe("UpdateStatus finalizer handling", func() {
	t := GinkgoT()

	tests := []struct {
		name       string
		finalizers []string
		conditions []metav1.Condition
		want       []string
	}{
		{
			name: "added when instances match",
			want: []string{grafanaFinalizer},
		},
		{
			name:       "removed when no instance matches",
			finalizers: []string{grafanaFinalizer},
			conditions: []metav1.Condition{noMatchingInstanceCondition(nil)},
		},
		{
			name:       "kept when matching instances are not ready",
			finalizers: []string{grafanaFinalizer},
			conditions: []metav1.Condition{noMatchingInstanceCondition(ErrInstancesNotReady)},
			want:       []string{grafanaFinalizer},
		},
		{
			name:       "not added when matching instances are not ready",
			conditions: []metav1.Condition{noMatchingInstanceCondition(ErrInstancesNotReady)},
		},
		{
			name:       "kept when fetching instances failed",
			finalizers: []string{grafanaFinalizer},
			conditions: []metav1.Condition{noMatchingInstanceCondition(errors.New("boom"))},
			want:       []string{grafanaFinalizer},
		},
	}

	for i, tt := range tests {
		It(tt.name, func() {
			cr := &v1beta1.GrafanaFolder{
				Namespace:  "default",
				Name:       fmt.Sprintf("update-status-finalizer-%d", i),
				Finalizers: tt.finalizers,
				Spec: v1beta1.GrafanaFolderSpec{
					GrafanaCommonSpec: commonSpecNoMatchingInstances,
				},
			}

			err := cl.Create(testCtx, cr)
			require.NoError(t, err)

			cr.Status.Conditions = tt.conditions

			UpdateStatus(testCtx, cl, cr)

			err = cl.Get(testCtx, client.ObjectKeyFromObject(cr), cr)
			require.NoError(t, err)
			assert.Equal(t, tt.want, cr.Finalizers)

			err = removeFinalizer(testCtx, cl, cr)
			require.NoError(t, err)

			err = cl.Delete(testCtx, cr)
			require.NoError(t, err)
		})
	}
})

func noMatchingInstanceCondition(err error) metav1.Condition {
	var conditions []metav1.Condition

	setNoMatchingInstancesCondition(&conditions, 1, err)

	return conditions[0]
}
