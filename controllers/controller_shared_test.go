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
	"context"
	"errors"
	"testing"
	"time"

	"github.com/grafana/grafana-operator/v5/api/v1beta1"
	"github.com/grafana/grafana-operator/v5/pkg/tk8s"
	. "github.com/onsi/ginkgo/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// Reusable objectMetas and CommonSpecs to make test tables less verbose
var (
	objectMetaNoMatchingInstances = metav1.ObjectMeta{
		Namespace: "default",
		Name:      "no-match",
	}
	commonSpecNoMatchingInstances = v1beta1.GrafanaCommonSpec{
		InstanceSelector: &metav1.LabelSelector{
			MatchLabels: map[string]string{"no-matching-instances": "test"},
		},
	}

	objectMetaSuspended = metav1.ObjectMeta{
		Namespace: "default",
		Name:      "suspended",
	}
	commonSpecSuspended = v1beta1.GrafanaCommonSpec{
		Suspend: true,
		InstanceSelector: &metav1.LabelSelector{
			MatchLabels: map[string]string{"suspended": "test"},
		},
	}

	objectMetaApplyFailed = metav1.ObjectMeta{
		Namespace: "default",
		Name:      "apply-failed",
	}
	commonSpecApplyFailed = v1beta1.GrafanaCommonSpec{
		InstanceSelector: &metav1.LabelSelector{
			MatchLabels: map[string]string{"apply-failed": "test"},
		},
	}

	objectMetaInvalidSpec = metav1.ObjectMeta{
		Namespace: "default",
		Name:      "invalid-spec",
	}
	commonSpecInvalidSpec = v1beta1.GrafanaCommonSpec{
		InstanceSelector: &metav1.LabelSelector{
			MatchLabels: map[string]string{"invalid-spec": "test"},
		},
	}

	objectMetaSynchronized = metav1.ObjectMeta{
		Namespace: "default",
		Name:      "synchronized",
	}
	commonSpecSynchronized = v1beta1.GrafanaCommonSpec{
		InstanceSelector: &metav1.LabelSelector{
			MatchLabels: map[string]string{"synchronized": "test"},
		},
	}
)

func TestLabelsSatisfyMatchExpressions(t *testing.T) {
	tests := []struct {
		name             string
		labels           map[string]string
		matchExpressions []metav1.LabelSelectorRequirement
		want             bool
	}{
		{
			name:             "No labels and no expressions",
			labels:           map[string]string{},
			matchExpressions: []metav1.LabelSelectorRequirement{},
			want:             true,
		},
		{
			name:   "No labels does not match Exists",
			labels: map[string]string{},
			matchExpressions: []metav1.LabelSelectorRequirement{
				{
					Operator: metav1.LabelSelectorOpExists,
					Key:      "dashboards",
				},
			},
			want: false,
		},
		{
			name:   "No labels matches DoesNotExist",
			labels: map[string]string{},
			matchExpressions: []metav1.LabelSelectorRequirement{
				{
					Operator: metav1.LabelSelectorOpDoesNotExist,
					Key:      "dashboards",
				},
			},
			want: true,
		},
		{
			name:   "No labels does not match In",
			labels: map[string]string{},
			matchExpressions: []metav1.LabelSelectorRequirement{
				{
					Operator: metav1.LabelSelectorOpIn,
					Key:      "dashboards",
					Values: []string{
						"grafana",
					},
				},
			},
			want: false,
		},
		{
			name:   "No labels matches NotIn",
			labels: map[string]string{},
			matchExpressions: []metav1.LabelSelectorRequirement{
				{
					Operator: metav1.LabelSelectorOpNotIn,
					Key:      "dashboards",
					Values: []string{
						"grafana",
					},
				},
			},
			want: true,
		},
		{
			name: "No matchExpressions",
			labels: map[string]string{
				"dashboards": "grafana",
			},
			matchExpressions: []metav1.LabelSelectorRequirement{},
			want:             true,
		},
		{
			name: "Matches DoesNotExist",
			labels: map[string]string{
				"dashboards": "grafana",
			},
			matchExpressions: []metav1.LabelSelectorRequirement{
				{
					Operator: metav1.LabelSelectorOpDoesNotExist,
					Key:      "dashboards",
				},
			},
			want: false,
		},
		{
			name: "Matches Exists",
			labels: map[string]string{
				"dashboards": "grafana",
			},
			matchExpressions: []metav1.LabelSelectorRequirement{
				{
					Operator: metav1.LabelSelectorOpExists,
					Key:      "dashboards",
				},
			},
			want: true,
		},
		{
			name: "Matches In",
			labels: map[string]string{
				"dashboards": "grafana",
			},
			matchExpressions: []metav1.LabelSelectorRequirement{
				{
					Operator: metav1.LabelSelectorOpIn,
					Key:      "dashboards",
					Values: []string{
						"grafana",
					},
				},
			},
			want: true,
		},
		{
			name: "Matches NotIn",
			labels: map[string]string{
				"dashboards": "grafana",
			},
			matchExpressions: []metav1.LabelSelectorRequirement{
				{
					Operator: metav1.LabelSelectorOpNotIn,
					Key:      "dashboards",
					Values: []string{
						"grafana",
					},
				},
			},
			want: false,
		},
		{
			name: "Does not match In",
			labels: map[string]string{
				"dashboards": "grafana",
			},
			matchExpressions: []metav1.LabelSelectorRequirement{
				{
					Operator: metav1.LabelSelectorOpIn,
					Key:      "dashboards",
					Values: []string{
						"grafana-external",
					},
				},
			},
			want: false,
		},
		{
			name: "Does not match NotIn",
			labels: map[string]string{
				"dashboards": "grafana",
			},
			matchExpressions: []metav1.LabelSelectorRequirement{
				{
					Operator: metav1.LabelSelectorOpNotIn,
					Key:      "dashboards",
					Values: []string{
						"grafana-external",
					},
				},
			},
			want: true,
		},
		{
			name: "Matches multiple expressions",
			labels: map[string]string{
				"dashboards":  "grafana",
				"environment": "production",
			},
			matchExpressions: []metav1.LabelSelectorRequirement{
				{
					Operator: metav1.LabelSelectorOpIn,
					Key:      "dashboards",
					Values: []string{
						"grafana",
					},
				},
				{
					Operator: metav1.LabelSelectorOpIn,
					Key:      "environment",
					Values: []string{
						"production",
					},
				},
			},
			want: true,
		},
		{
			name: "Does not match one of expressions (matching labels, different value)",
			labels: map[string]string{
				"dashboards":  "grafana",
				"environment": "production",
			},
			matchExpressions: []metav1.LabelSelectorRequirement{
				{
					Operator: metav1.LabelSelectorOpIn,
					Key:      "dashboards",
					Values: []string{
						"grafana",
					},
				},
				{
					Operator: metav1.LabelSelectorOpIn,
					Key:      "environment",
					Values: []string{
						"development",
					},
				},
			},
			want: false,
		},
		{
			name: "Does not match any of expressions (different labels)",
			labels: map[string]string{
				"random-label-1": "random-value-1",
				"random-label-2": "random-value-2",
			},
			matchExpressions: []metav1.LabelSelectorRequirement{
				{
					Operator: metav1.LabelSelectorOpIn,
					Key:      "dashboards",
					Values: []string{
						"grafana",
					},
				},
				{
					Operator: metav1.LabelSelectorOpIn,
					Key:      "environment",
					Values: []string{
						"development",
					},
				},
			},
			want: false,
		},
		{
			name: "Missing label matches DoesNotExist",
			labels: map[string]string{
				"random-label": "random-value",
			},
			matchExpressions: []metav1.LabelSelectorRequirement{
				{
					Operator: metav1.LabelSelectorOpDoesNotExist,
					Key:      "dashboards",
				},
			},
			want: true,
		},
		{
			name: "Missing label matches NotIn",
			labels: map[string]string{
				"random-label": "random-value",
			},
			matchExpressions: []metav1.LabelSelectorRequirement{
				{
					Operator: metav1.LabelSelectorOpNotIn,
					Key:      "dashboards",
					Values: []string{
						"grafana",
					},
				},
			},
			want: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := labelsSatisfyMatchExpressions(tt.labels, tt.matchExpressions)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestUpdatePluginConfigMap(t *testing.T) {
	tests := []struct {
		name          string
		cm            *corev1.ConfigMap
		value         []byte
		key           string
		deprecatedKey string
		want          bool
		wantCM        *corev1.ConfigMap
	}{
		{
			name:          "empty ConfigMap",
			cm:            &corev1.ConfigMap{},
			value:         []byte("1"),
			key:           "a",
			deprecatedKey: "b",
			want:          true,
			wantCM: &corev1.ConfigMap{
				BinaryData: map[string][]byte{
					"a": []byte("1"),
				},
			},
		},
		{
			name: "naming migration",
			cm: &corev1.ConfigMap{
				BinaryData: map[string][]byte{
					"deprecated": []byte("1"),
				},
			},
			value:         []byte("1"),
			key:           "new",
			deprecatedKey: "deprecated",
			want:          true,
			wantCM: &corev1.ConfigMap{
				BinaryData: map[string][]byte{
					"new": []byte("1"),
				},
			},
		},
		{
			name: "updated list of plugins",
			cm: &corev1.ConfigMap{
				BinaryData: map[string][]byte{
					"a": []byte("1"),
				},
			},
			value:         []byte("2"),
			key:           "a",
			deprecatedKey: "b",
			want:          true,
			wantCM: &corev1.ConfigMap{
				BinaryData: map[string][]byte{
					"a": []byte("2"),
				},
			},
		},
		{
			name: "same list of plugins",
			cm: &corev1.ConfigMap{
				BinaryData: map[string][]byte{
					"a": []byte("1"),
				},
			},
			value:         []byte("1"),
			key:           "a",
			deprecatedKey: "b",
			want:          false,
			wantCM: &corev1.ConfigMap{
				BinaryData: map[string][]byte{
					"a": []byte("1"),
				},
			},
		},
		{
			name: "removed plugin (nil)",
			cm: &corev1.ConfigMap{
				BinaryData: map[string][]byte{
					"a": []byte("1"),
				},
			},
			value:         nil,
			key:           "a",
			deprecatedKey: "b",
			want:          true,
			wantCM: &corev1.ConfigMap{
				BinaryData: map[string][]byte{},
			},
		},
		{
			name: "removed plugin (empty slice)",
			cm: &corev1.ConfigMap{
				BinaryData: map[string][]byte{
					"a": []byte("1"),
				},
			},
			value:         []byte{},
			key:           "a",
			deprecatedKey: "b",
			want:          true,
			wantCM: &corev1.ConfigMap{
				BinaryData: map[string][]byte{},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := updatePluginConfigMap(tt.cm, tt.value, tt.key, tt.deprecatedKey)

			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.wantCM, tt.cm)
		})
	}
}

func TestMergeReconcileErrors(t *testing.T) {
	tests := []struct {
		name    string
		sources []map[string]string
		want    map[string]string
	}{
		{
			name: "Merge multiple maps",
			sources: []map[string]string{
				{
					"default-grafana": "error1",
				},
				{
					"default-grafana": "error2",
				},
				{
					"default-grafana2": "error3",
				},
			},
			want: map[string]string{
				"default-grafana":  "error1; error2",
				"default-grafana2": "error3",
			},
		},
		{
			name: "Nil maps are properly handled",
			sources: []map[string]string{
				nil,
				{
					"default-grafana": "error1",
				},
			},
			want: map[string]string{
				"default-grafana": "error1",
			},
		},
		{
			name: "Empty maps are properly handled",
			sources: []map[string]string{
				{},
				{},
			},
			want: map[string]string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := mergeReconcileErrors(tt.sources...)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestGetGrafanaRefValue(t *testing.T) {
	tests := []struct {
		name     string
		instance *v1beta1.Grafana
		selector *corev1.ObjectFieldSelector
		want     string
		wantErr  error
	}{
		{
			name: "Get simple value",
			instance: &v1beta1.Grafana{
				Spec: v1beta1.GrafanaSpec{
					Version: "0.0.1",
				},
			},
			selector: &corev1.ObjectFieldSelector{
				FieldPath: "spec.version",
			},
			want: "0.0.1",
		},
		{
			name: "Get value with dots",
			instance: &v1beta1.Grafana{
				Annotations: map[string]string{
					"foo.bar/baz": "some-value",
				},
			},
			selector: &corev1.ObjectFieldSelector{
				FieldPath: "metadata.annotations.[foo.bar/baz]",
			},
			want: "some-value",
		},
		{
			name:     "Get missing value",
			instance: &v1beta1.Grafana{},
			selector: &corev1.ObjectFieldSelector{
				FieldPath: "metadata.annotations.[foo.bar/baz]",
			},
			wantErr: errors.New("field 'metadata.annotations.[foo.bar/baz]' not found"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := getGrafanaRefValue(tt.instance, tt.selector)
			if tt.wantErr != nil {
				assert.Equal(t, tt.wantErr, err)
			} else {
				require.NoError(t, err)
			}

			assert.Equal(t, tt.want, got)
		})
	}
}

var _ = Describe("GetMatchingInstances functions", Ordered, func() {
	t := GinkgoT()

	ns := corev1.Namespace{
		Name: "matching-instances",
	}
	allowFolder := v1beta1.GrafanaFolder{
		Namespace: ns.Name,
		Name:      "allow-cross-namespace",
		Spec: v1beta1.GrafanaFolderSpec{
			GrafanaCommonSpec: v1beta1.GrafanaCommonSpec{
				AllowCrossNamespaceImport: true,
				InstanceSelector: &metav1.LabelSelector{
					MatchLabels: map[string]string{"matching-instances": "test"},
				},
			},
		},
	}
	// Create duplicate resources, changing key fields
	denyFolder := allowFolder.DeepCopy()
	denyFolder.Name = "deny-cross-namespace"
	denyFolder.Spec.AllowCrossNamespaceImport = false

	matchAllFolder := allowFolder.DeepCopy()
	matchAllFolder.Name = "match-all-grafanas"
	matchAllFolder.Spec.InstanceSelector = &metav1.LabelSelector{} // InstanceSelector is never nil

	BaseGrafana := v1beta1.Grafana{
		Namespace: ns.Name,
		Name:      "instance",
		Labels:    map[string]string{"matching-instances": "test"},
		Spec:      v1beta1.GrafanaSpec{},
	}
	matchesNothingGrafana := BaseGrafana.DeepCopy()
	matchesNothingGrafana.Name = "no-labels-instance"
	matchesNothingGrafana.Labels = nil

	// Status update is skipped for this
	unreadyGrafana := BaseGrafana.DeepCopy()
	unreadyGrafana.Name = "unready-instance"

	createCRs := []client.Object{&ns, &allowFolder, denyFolder, matchAllFolder, unreadyGrafana}

	// Pre-create all resources
	BeforeAll(func() { // Necessary to use assertions
		for _, cr := range createCRs {
			err := cl.Create(testCtx, cr)
			require.NoError(t, err)
		}

		grafanas := []v1beta1.Grafana{BaseGrafana, *matchesNothingGrafana}
		for _, instance := range grafanas {
			err := cl.Create(testCtx, &instance)
			require.NoError(t, err)

			// Apply status to pass instance ready check
			instance.Status.Stage = v1beta1.OperatorStageComplete
			instance.Status.StageStatus = v1beta1.OperatorStageResultSuccess

			err = cl.Status().Update(testCtx, &instance)
			require.NoError(t, err)
		}
	})

	Context("Ensure AllowCrossNamespaceImport is upheld by GetScopedMatchingInstances", func() {
		It("Finds all ready instances when instanceSelector is empty", func() {
			instances, err := GetScopedMatchingInstances(testCtx, cl, matchAllFolder)
			require.NoError(t, err)
			assert.NotEmpty(t, instances)
			assert.Len(t, instances, 2+2) // +2 To account for instances created in controllers/suite_test.go to provoke conditions
		})
		It("Finds all ready and Matching instances", func() {
			instances, err := GetScopedMatchingInstances(testCtx, cl, &allowFolder)
			require.NoError(t, err)
			assert.NotEmpty(t, instances)
			assert.Len(t, instances, 2)
		})
		It("Finds matching and ready and matching instance in namespace", func() {
			instances, err := GetScopedMatchingInstances(testCtx, cl, denyFolder)
			require.NoError(t, err)
			assert.NotEmpty(t, instances)
			assert.Len(t, instances, 1)
		})
		It("Ignores unready instances outside the namespace when finalizing", func() {
			outsideFolder := denyFolder.DeepCopy()
			outsideFolder.Namespace = "default"

			instances, err := getScopedMatchingInstancesForFinalize(testCtx, cl, outsideFolder)
			require.NoError(t, err)

			for _, instance := range instances {
				assert.Equal(t, "default", instance.Namespace)
			}
		})
	})
})

type errTypeA struct{}

func (e errTypeA) Error() string {
	return "a"
}

type errTypeB struct{}

func (e errTypeB) Error() string {
	return "B"
}

func TestIsErrorType(t *testing.T) {
	var (
		errA errTypeA
		errB errTypeB
	)

	t.Run("same type", func(t *testing.T) {
		want := true
		got := IsErrorType[errTypeA](errA)
		assert.Equal(t, want, got)
	})

	t.Run("different type", func(t *testing.T) {
		want := false
		got := IsErrorType[errTypeA](errB)
		assert.Equal(t, want, got)
	})
}

func TestIsNotErrorType(t *testing.T) {
	var (
		errA errTypeA
		errB errTypeB
	)

	t.Run("same type", func(t *testing.T) {
		want := false
		got := IsNotErrorType[errTypeA](errA)
		assert.Equal(t, want, got)
	})

	t.Run("different type", func(t *testing.T) {
		want := true
		got := IsNotErrorType[errTypeA](errB)
		assert.Equal(t, want, got)
	})
}

func TestRemoveFinalizer(t *testing.T) {
	t.Parallel()

	const extraFinalizer = "extraFinalizer"

	cr := &corev1.ConfigMap{
		Namespace: "default",
		Name:      "test",
		Finalizers: []string{
			grafanaFinalizer,
			extraFinalizer,
		},
	}

	ctx := context.Background()
	cl := tk8s.GetFakeClient(t)

	err := cl.Create(ctx, cr)
	require.NoError(t, err)

	err = removeFinalizer(ctx, cl, cr)
	require.NoError(t, err)

	// Make sure the finalizer is removed from the object
	assert.NotContains(t, cr.GetFinalizers(), grafanaFinalizer)

	// Fetch the CR from API-server to make sure the finalizer is gone there as well
	cr.Finalizers = []string{}
	key := tk8s.GetRequestKey(t, cr)

	err = cl.Get(ctx, key, cr)
	require.NoError(t, err)

	want := []string{extraFinalizer}
	got := cr.GetFinalizers()

	assert.Equal(t, want, got)
}

func TestExceptDeploymentReplicas(t *testing.T) {
	tests := []struct {
		name string
		old  appsv1.DeploymentStatus
		new  appsv1.DeploymentStatus
		want bool
	}{
		{
			name: "no change",
			old:  appsv1.DeploymentStatus{Replicas: 1, ReadyReplicas: 1},
			new:  appsv1.DeploymentStatus{Replicas: 1, ReadyReplicas: 1},
			want: false,
		},
		{
			name: "replicas changed",
			old:  appsv1.DeploymentStatus{Replicas: 1},
			new:  appsv1.DeploymentStatus{Replicas: 2},
			want: true,
		},
		{
			name: "first replica ready",
			old:  appsv1.DeploymentStatus{Replicas: 1},
			new:  appsv1.DeploymentStatus{Replicas: 1, ReadyReplicas: 1},
			want: true,
		},
		{
			name: "last ready replica gone",
			old:  appsv1.DeploymentStatus{Replicas: 1, ReadyReplicas: 1},
			new:  appsv1.DeploymentStatus{Replicas: 1},
			want: false,
		},
		{
			name: "more replicas ready",
			old:  appsv1.DeploymentStatus{Replicas: 2, ReadyReplicas: 1},
			new:  appsv1.DeploymentStatus{Replicas: 2, ReadyReplicas: 2},
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := exceptDeploymentReplicas()(&appsv1.Deployment{Status: tt.old}, &appsv1.Deployment{Status: tt.new})
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestGrafanaBecameSelectable(t *testing.T) {
	ready := v1beta1.GrafanaStatus{
		Stage:       v1beta1.OperatorStageComplete,
		StageStatus: v1beta1.OperatorStageResultSuccess,
	}
	labels := map[string]string{"dashboards": "grafana"}

	updates := []struct {
		name string
		old  *v1beta1.Grafana
		new  *v1beta1.Grafana
		want bool
	}{
		{
			name: "becomes ready",
			old:  &v1beta1.Grafana{Status: v1beta1.GrafanaStatus{Stage: v1beta1.OperatorStageDeployment, StageStatus: v1beta1.OperatorStageResultInProgress}},
			new:  &v1beta1.Grafana{Status: ready},
			want: true,
		},
		{
			name: "first status",
			old:  &v1beta1.Grafana{},
			new:  &v1beta1.Grafana{Status: ready},
			want: true,
		},
		{
			name: "recovers from failed complete stage",
			old:  &v1beta1.Grafana{Status: v1beta1.GrafanaStatus{Stage: v1beta1.OperatorStageComplete, StageStatus: v1beta1.OperatorStageResultFailed}},
			new:  &v1beta1.Grafana{Status: ready},
			want: true,
		},
		{
			name: "label added to ready instance",
			old:  &v1beta1.Grafana{Status: ready},
			new:  &v1beta1.Grafana{Labels: labels, Status: ready},
			want: true,
		},
		{
			name: "label changed on unready instance",
			old:  &v1beta1.Grafana{},
			new:  &v1beta1.Grafana{Labels: labels},
			want: false,
		},
		{
			name: "no change",
			old:  &v1beta1.Grafana{Labels: labels, Status: ready},
			new:  &v1beta1.Grafana{Labels: labels, Status: ready},
			want: false,
		},
		{
			name: "status resource list changed",
			old:  &v1beta1.Grafana{Status: ready},
			new: &v1beta1.Grafana{Status: v1beta1.GrafanaStatus{
				Stage:       ready.Stage,
				StageStatus: ready.StageStatus,
				Dashboards:  v1beta1.NamespacedResourceList{"default/dashboard/uid"},
				Datasources: v1beta1.NamespacedResourceList{"default/datasource/uid"},
			}},
			want: false,
		},
		{
			name: "spec changed",
			old:  &v1beta1.Grafana{Generation: 1, Status: ready},
			new: &v1beta1.Grafana{
				Generation: 2,
				Spec:       v1beta1.GrafanaSpec{Version: "12.0.0"},
				Status:     ready,
			},
			want: false,
		},
		{
			name: "becomes unready",
			old:  &v1beta1.Grafana{Status: ready},
			new:  &v1beta1.Grafana{Status: v1beta1.GrafanaStatus{Stage: v1beta1.OperatorStageComplete, StageStatus: v1beta1.OperatorStageResultFailed}},
			want: false,
		},
	}

	p := grafanaBecameSelectable()

	for _, tt := range updates {
		t.Run("update: "+tt.name, func(t *testing.T) {
			got := p.Update(event.UpdateEvent{ObjectOld: tt.old, ObjectNew: tt.new})
			assert.Equal(t, tt.want, got)
		})
	}

	t.Run("update: other kinds are ignored", func(t *testing.T) {
		got := p.Update(event.UpdateEvent{ObjectOld: &corev1.ConfigMap{}, ObjectNew: &corev1.ConfigMap{Labels: labels}})
		assert.False(t, got)
	})

	t.Run("create: ready instance", func(t *testing.T) {
		assert.True(t, p.Create(event.CreateEvent{Object: &v1beta1.Grafana{Status: ready}}))
	})

	t.Run("create: unready instance", func(t *testing.T) {
		assert.False(t, p.Create(event.CreateEvent{Object: &v1beta1.Grafana{}}))
	})

	t.Run("delete and generic", func(t *testing.T) {
		assert.False(t, p.Delete(event.DeleteEvent{Object: &v1beta1.Grafana{Status: ready}}))
		assert.False(t, p.Generic(event.GenericEvent{Object: &v1beta1.Grafana{Status: ready}}))
	})
}

func TestRequestsForAllOf(t *testing.T) {
	folders := []client.Object{
		&v1beta1.GrafanaFolder{Namespace: "a", Name: "one"},
		&v1beta1.GrafanaFolder{Namespace: "b", Name: "two"},
	}
	other := &v1beta1.GrafanaMuteTiming{Namespace: "a", Name: "other-kind"}

	s := runtime.NewScheme()
	require.NoError(t, v1beta1.AddToScheme(s))

	newClient := func(funcs interceptor.Funcs, objs ...client.Object) client.Client {
		return fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).WithInterceptorFuncs(funcs).Build()
	}

	t.Run("returns every resource of the kind in all namespaces", func(t *testing.T) {
		cl := newClient(interceptor.Funcs{}, append(folders, other)...)

		got := requestsForAllOf(cl, &v1beta1.GrafanaFolder{})(t.Context(), &v1beta1.Grafana{})

		want := []reconcile.Request{
			{Namespace: "a", Name: "one"},
			{Namespace: "b", Name: "two"},
		}
		assert.ElementsMatch(t, want, got)
	})

	t.Run("returns nothing when listing fails", func(t *testing.T) {
		cl := newClient(interceptor.Funcs{
			List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
				return errors.New("list failed")
			},
		}, folders...)

		got := requestsForAllOf(cl, &v1beta1.GrafanaFolder{})(t.Context(), &v1beta1.Grafana{})

		assert.Empty(t, got)
	})

	t.Run("returns nothing for a kind missing from the scheme", func(t *testing.T) {
		cl := newClient(interceptor.Funcs{}, folders...)

		got := requestsForAllOf(cl, &unstructured.Unstructured{})(t.Context(), &v1beta1.Grafana{})

		assert.Empty(t, got)
	})
}

func TestRequeueAfter(t *testing.T) {
	tests := []struct {
		name string
		cfg  *Config
		spec *metav1.Duration
		want time.Duration
	}{
		{
			name: "default when nothing is configured",
			want: DefaultReSyncPeriod,
		},
		{
			name: "operator config overrides the default",
			cfg:  &Config{ResyncPeriod: time.Hour},
			want: time.Hour,
		},
		{
			name: "resource overrides operator config",
			cfg:  &Config{ResyncPeriod: time.Hour},
			spec: &metav1.Duration{Duration: 30 * time.Second},
			want: 30 * time.Second,
		},
		{
			name: "zero on the resource overrides operator config",
			cfg:  &Config{ResyncPeriod: time.Hour},
			spec: &metav1.Duration{},
			want: 0,
		},
		{
			name: "zero period is not turned into a requeue",
			cfg:  &Config{},
			want: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			upper := tt.want + time.Duration(float64(tt.want)*resyncJitterFactor)
			seen := map[time.Duration]struct{}{}

			for range 100 {
				got := tt.cfg.requeueAfter(tt.spec)
				assert.GreaterOrEqual(t, got, tt.want, "never resync earlier than configured")
				assert.LessOrEqual(t, got, upper)

				seen[got] = struct{}{}
			}

			if tt.want > 0 {
				assert.Greater(t, len(seen), 1, "period should be jittered")
			}
		})
	}
}
