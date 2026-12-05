package controllers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	genapi "github.com/grafana/grafana-openapi-client-go/client"
	"github.com/grafana/grafana-openapi-client-go/client/datasources"
	"github.com/grafana/grafana-openapi-client-go/models"
	"github.com/grafana/grafana-operator/v5/api/v1beta1"
	grafanaclient "github.com/grafana/grafana-operator/v5/controllers/client"
	"github.com/grafana/grafana-operator/v5/pkg/tk8s"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	. "github.com/onsi/ginkgo/v2"
)

func TestGetDatasourceContent(t *testing.T) {
	reconciler := &GrafanaDatasourceReconciler{
		Client: cl,
	}

	t.Run("secureJsonData is preserved", func(t *testing.T) {
		secureJSONData := []byte(`{"httpHeaderValue1": "Bearer ${PROMETHEUS_TOKEN}"}`)
		secureJSONDataRaw := (*json.RawMessage)(&secureJSONData)
		// Here, we only check if contents of secureJsonData is preserved, not secrets replacement
		want := "Bearer ${PROMETHEUS_TOKEN}"

		cr := &v1beta1.GrafanaDatasource{
			Spec: v1beta1.GrafanaDatasourceSpec{
				Datasource: &v1beta1.GrafanaDatasourceInternal{
					SecureJSONData: *secureJSONDataRaw,
				},
			},
		}

		content, hash, err := reconciler.buildDatasourceModel(testCtx, cr)
		got := content.SecureJSONData["httpHeaderValue1"]

		require.NoError(t, err)
		assert.NotEmpty(t, hash)
		assert.Equal(t, want, got)
	})

	newCR := func(url string) *v1beta1.GrafanaDatasource {
		return &v1beta1.GrafanaDatasource{
			Spec: v1beta1.GrafanaDatasourceSpec{
				CustomUID: "stable-hash",
				Datasource: &v1beta1.GrafanaDatasourceInternal{
					Name:           "prometheus",
					Type:           "prometheus",
					Access:         "proxy",
					URL:            url,
					JSONData:       json.RawMessage(`{"timeInterval": "10s", "tlsSkipVerify": true, "httpHeaderName1": "Authorization"}`),
					SecureJSONData: json.RawMessage(`{"httpHeaderValue1": "Bearer token"}`),
				},
			},
		}
	}

	t.Run("hash is stable for an unchanged spec", func(t *testing.T) {
		_, want, err := reconciler.buildDatasourceModel(testCtx, newCR("http://prometheus:9090"))
		require.NoError(t, err)

		for range 100 {
			_, got, err := reconciler.buildDatasourceModel(testCtx, newCR("http://prometheus:9090"))
			require.NoError(t, err)
			require.Equal(t, want, got)
		}
	})

	t.Run("hash changes when the spec changes", func(t *testing.T) {
		_, a, err := reconciler.buildDatasourceModel(testCtx, newCR("http://prometheus:9090"))
		require.NoError(t, err)

		_, b, err := reconciler.buildDatasourceModel(testCtx, newCR("http://prometheus:9091"))
		require.NoError(t, err)

		assert.NotEqual(t, a, b)
	})
}

func TestDatasourceExists(t *testing.T) {
	const (
		listPath = "GET /api/datasources"
		byUID    = "GET /api/datasources/uid/cr-uid"
	)

	respond := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			fmt.Fprint(w, body)
		}
	}

	notFound := respond(http.StatusNotFound, `{"message": "Data source not found"}`)
	serverError := respond(http.StatusInternalServerError, `{"message": "boom"}`)
	list := respond(http.StatusOK, `[
		{"uid": "other-uid", "name": "other"},
		{"uid": "remote-uid", "name": "prometheus"}
	]`)

	tests := []struct {
		name       string
		handlers   map[string]http.HandlerFunc
		wantExists bool
		wantUID    string
		wantErr    string
		wantCalls  []string
	}{
		{
			name: "found by uid without listing",
			handlers: map[string]http.HandlerFunc{
				byUID:    respond(http.StatusOK, `{"uid": "cr-uid", "name": "renamed-in-grafana"}`),
				listPath: list,
			},
			wantExists: true,
			wantUID:    "cr-uid",
			wantCalls:  []string{byUID},
		},
		{
			name: "unknown uid is adopted by name",
			handlers: map[string]http.HandlerFunc{
				byUID:    notFound,
				listPath: list,
			},
			wantExists: true,
			wantUID:    "remote-uid",
			wantCalls:  []string{byUID, listPath},
		},
		{
			name: "not found by uid or name",
			handlers: map[string]http.HandlerFunc{
				byUID:    notFound,
				listPath: respond(http.StatusOK, `[]`),
			},
			wantCalls: []string{byUID, listPath},
		},
		{
			name: "uid lookup failure is not treated as missing",
			handlers: map[string]http.HandlerFunc{
				byUID:    serverError,
				listPath: list,
			},
			wantErr:   "fetching data source by uid cr-uid",
			wantCalls: []string{byUID},
		},
		{
			name: "forbidden uid lookup is not treated as missing",
			handlers: map[string]http.HandlerFunc{
				byUID:    respond(http.StatusForbidden, `{"message": "forbidden"}`),
				listPath: list,
			},
			wantErr:   "fetching data source by uid cr-uid",
			wantCalls: []string{byUID},
		},
		{
			name: "list failure",
			handlers: map[string]http.HandlerFunc{
				byUID:    notFound,
				listPath: serverError,
			},
			wantErr:   "fetching data sources",
			wantCalls: []string{byUID, listPath},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls []string

			mux := http.NewServeMux()
			for pattern, handler := range tt.handlers {
				mux.HandleFunc(pattern, func(w http.ResponseWriter, req *http.Request) {
					calls = append(calls, pattern)

					handler(w, req)
				})
			}

			ts := httptest.NewServer(mux)
			t.Cleanup(ts.Close)

			u, err := url.Parse(ts.URL)
			require.NoError(t, err)

			gClient := genapi.NewHTTPClientWithConfig(nil, &genapi.TransportConfig{
				Schemes:  []string{u.Scheme},
				Host:     u.Host,
				BasePath: "/api",
			})

			r := &GrafanaDatasourceReconciler{}

			exists, uid, err := r.Exists(gClient, "cr-uid", "prometheus")
			if tt.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tt.wantErr)
			}

			assert.Equal(t, tt.wantExists, exists)
			assert.Equal(t, tt.wantUID, uid)
			assert.Equal(t, tt.wantCalls, calls)
		})
	}
}

func TestDatasourceIndexing(t *testing.T) {
	reconciler := &GrafanaDatasourceReconciler{
		Client: cl,
	}

	t.Run("indexSecretSource returns correct secret references", func(t *testing.T) {
		ds := &v1beta1.GrafanaDatasource{
			Namespace: "test-namespace",
			Name:      "test-datasource",
			Spec: v1beta1.GrafanaDatasourceSpec{
				ValuesFrom: []v1beta1.ValueFrom{
					{
						ValueFrom: v1beta1.ValueFromSource{
							SecretKeyRef: tk8s.GetSecretKeySelector(t, "secret1", "key1"),
						},
					},
					{
						ValueFrom: v1beta1.ValueFromSource{
							SecretKeyRef: tk8s.GetSecretKeySelector(t, "secret2", "key2"),
						},
					},
					{
						ValueFrom: v1beta1.ValueFromSource{
							ConfigMapKeyRef: tk8s.GetConfigMapKeySelector(t, "configmap1", "key1"),
						},
					},
				},
			},
		}

		indexFunc := reconciler.indexSecretSource()
		result := indexFunc(ds)

		expected := []string{"test-namespace/secret1", "test-namespace/secret2"}
		require.Equal(t, expected, result)
	})

	t.Run("indexConfigMapSource returns correct configmap references", func(t *testing.T) {
		ds := &v1beta1.GrafanaDatasource{
			Namespace: "test-namespace",
			Name:      "test-datasource",
			Spec: v1beta1.GrafanaDatasourceSpec{
				ValuesFrom: []v1beta1.ValueFrom{
					{
						ValueFrom: v1beta1.ValueFromSource{
							SecretKeyRef: tk8s.GetSecretKeySelector(t, "secret1", "key1"),
						},
					},
					{
						ValueFrom: v1beta1.ValueFromSource{
							ConfigMapKeyRef: tk8s.GetConfigMapKeySelector(t, "configmap1", "key1"),
						},
					},
					{
						ValueFrom: v1beta1.ValueFromSource{
							ConfigMapKeyRef: tk8s.GetConfigMapKeySelector(t, "configmap2", "key2"),
						},
					},
				},
			},
		}

		indexFunc := reconciler.indexConfigMapSource()
		result := indexFunc(ds)

		expected := []string{"test-namespace/configmap1", "test-namespace/configmap2"}
		require.Equal(t, expected, result)
	})

	t.Run("indexSecretSource returns empty slice when no secret references", func(t *testing.T) {
		ds := &v1beta1.GrafanaDatasource{
			Namespace: "test-namespace",
			Name:      "test-datasource",
			Spec: v1beta1.GrafanaDatasourceSpec{
				ValuesFrom: []v1beta1.ValueFrom{
					{
						ValueFrom: v1beta1.ValueFromSource{
							ConfigMapKeyRef: tk8s.GetConfigMapKeySelector(t, "configmap1", "key1"),
						},
					},
				},
			},
		}

		indexFunc := reconciler.indexSecretSource()
		result := indexFunc(ds)

		require.Empty(t, result)
	})

	t.Run("indexConfigMapSource returns empty slice when no configmap references", func(t *testing.T) {
		ds := &v1beta1.GrafanaDatasource{
			Namespace: "test-namespace",
			Name:      "test-datasource",
			Spec: v1beta1.GrafanaDatasourceSpec{
				ValuesFrom: []v1beta1.ValueFrom{
					{
						ValueFrom: v1beta1.ValueFromSource{
							SecretKeyRef: tk8s.GetSecretKeySelector(t, "secret1", "key1"),
						},
					},
				},
			},
		}

		indexFunc := reconciler.indexConfigMapSource()
		result := indexFunc(ds)

		require.Empty(t, result)
	})
}

var _ = Describe("Datasource: substitute reference values", func() {
	t := GinkgoT()

	It("Correctly substitutes valuesFrom", func() {
		cm := &corev1.ConfigMap{
			Namespace: "default",
			Name:      "ds-valuesfrom-configmap",
			Data: map[string]string{
				"customTraceId": "substituted",
			},
		}
		sc := &corev1.Secret{
			Namespace: "default",
			Name:      "ds-values-from-secret",
			StringData: map[string]string{
				"PROMETHEUS_TOKEN": "secret_token",
				"URL":              "https://demo.promlabs.com",
			},
		}
		ds := &v1beta1.GrafanaDatasource{
			Namespace: "default",
			Name:      "substitute-reference-values",
			Spec: v1beta1.GrafanaDatasourceSpec{
				GrafanaCommonSpec: v1beta1.GrafanaCommonSpec{
					InstanceSelector: &metav1.LabelSelector{
						MatchLabels: map[string]string{
							"dashboards": "grafana",
						},
					},
				},
				CustomUID: "substitute",
				ValuesFrom: []v1beta1.ValueFrom{
					{
						TargetPath: "secureJsonData.httpHeaderValue1",
						ValueFrom: v1beta1.ValueFromSource{
							SecretKeyRef: tk8s.GetSecretKeySelector(t, sc.Name, "PROMETHEUS_TOKEN"),
						},
					},
					{
						TargetPath: "url",
						ValueFrom: v1beta1.ValueFromSource{
							SecretKeyRef: tk8s.GetSecretKeySelector(t, sc.Name, "URL"),
						},
					},
					{
						TargetPath: "jsonData.exemplarTraceIdDestinations[1].name",
						ValueFrom: v1beta1.ValueFromSource{
							ConfigMapKeyRef: tk8s.GetConfigMapKeySelector(t, cm.Name, "customTraceId"),
						},
					},
				},
				Datasource: &v1beta1.GrafanaDatasourceInternal{
					Name:   "substitute-prometheus",
					Type:   "prometheus",
					Access: "proxy",
					URL:    "${URL}",
					JSONData: json.RawMessage([]byte(`{
						"tlsSkipVerify": true,
						"timeInterval": "10s",
						"httpHeaderName1": "Authorization",
						"exemplarTraceIdDestinations": [
							{"name": "traceID"},
							{"name": "${customTraceId}"}
						]
					}`)),
					SecureJSONData: json.RawMessage([]byte(`{
						"httpHeaderValue1": "Bearer ${PROMETHEUS_TOKEN}"
					}`)),
				},
			},
		}

		err := cl.Create(testCtx, cm)
		require.NoError(t, err)

		err = cl.Create(testCtx, sc)
		require.NoError(t, err)

		err = cl.Create(testCtx, ds)
		require.NoError(t, err)

		r := GrafanaDatasourceReconciler{Client: cl, Scheme: cl.Scheme()}
		req := tk8s.GetRequest(t, ds)

		_, err = r.Reconcile(testCtx, req)
		require.NoError(t, err)

		cr := &v1beta1.GrafanaDatasource{
			ObjectMeta: *ds.ObjectMeta.DeepCopy(),
		}

		condition := metav1.Condition{
			Type:   conditionDatasourceSynchronized,
			Reason: conditionReasonApplySuccessful,
		}

		err = r.Get(testCtx, req.NamespacedName, cr)
		require.NoError(t, err)

		hasCondition := tk8s.HasCondition(t, cr, condition)
		assert.True(t, hasCondition)

		gClient, err := grafanaclient.NewGeneratedGrafanaClient(testCtx, cl, externalGrafanaCr)
		require.NoError(t, err)

		model, err := gClient.Datasources.GetDataSourceByUID(ds.Spec.CustomUID)
		require.NoError(t, err)

		assert.Equal(t, "https://demo.promlabs.com", model.Payload.URL)
		assert.True(t, model.Payload.SecureJSONFields["httpHeaderValue1"])

		// Serialize and Derserialize jsonData
		b, err := json.Marshal(model.Payload.JSONData)
		require.NoError(t, err)

		type ExemplarTraceIDDestination struct {
			Name string `json:"name"`
		}

		type SubstitutedJSONData struct {
			ExemplarTraceIDDestinations []ExemplarTraceIDDestination `json:"exemplarTraceIdDestinations"`
		}

		var jsonData SubstitutedJSONData // map with array of

		err = json.Unmarshal(b, &jsonData)
		require.NoError(t, err)

		assert.Equal(t, "substituted", jsonData.ExemplarTraceIDDestinations[1].Name)
	})
})

var _ = Describe("Datasource: match existing datasources in Grafana", func() {
	t := GinkgoT()

	selector := &metav1.LabelSelector{
		MatchLabels: map[string]string{
			"dashboards": "grafana",
		},
	}

	It("matches a datasource with the same name and an unknown uid instead of creating a duplicate", func() {
		gClient, err := grafanaclient.NewGeneratedGrafanaClient(testCtx, cl, externalGrafanaCr)
		require.NoError(t, err)

		const name = "adopted-prometheus"

		existing := &models.AddDataSourceCommand{
			UID:    "pre-existing",
			Name:   name,
			Type:   "prometheus",
			Access: "proxy",
			URL:    "https://demo.promlabs.com",
		}

		_, err = gClient.Datasources.AddDataSource(existing) //nolint:errcheck
		require.NoError(t, err)

		ds := &v1beta1.GrafanaDatasource{
			Namespace: "default",
			Name:      "adopt-by-name",
			Spec: v1beta1.GrafanaDatasourceSpec{
				GrafanaCommonSpec: v1beta1.GrafanaCommonSpec{InstanceSelector: selector},
				CustomUID:         "adopt-by-name",
				Datasource: &v1beta1.GrafanaDatasourceInternal{
					Name:   name,
					Type:   "prometheus",
					Access: "proxy",
					URL:    "https://demo.promlabs.com",
				},
			},
		}

		err = cl.Create(testCtx, ds)
		require.NoError(t, err)

		r := GrafanaDatasourceReconciler{Client: cl, Scheme: cl.Scheme()}
		req := tk8s.GetRequest(t, ds)

		DeferCleanup(func() {
			err := cl.Delete(testCtx, ds)
			require.NoError(t, err)

			_, err = r.Reconcile(testCtx, req)
			require.NoError(t, err)

			items, err := gClient.Datasources.GetDataSources()
			require.NoError(t, err)

			for _, item := range items.Payload {
				if item.Name == name {
					_, err = gClient.Datasources.DeleteDataSourceByUID(item.UID) //nolint:errcheck
					require.NoError(t, err)
				}
			}
		})

		// Depending on the Grafana version, the update is rejected because it changes the uid.
		// Either way the existing datasource must be updated rather than a new one created.
		_, err = r.Reconcile(testCtx, req)
		if err != nil {
			require.ErrorContains(t, err, "updateDataSourceByUID")
		}

		items, err := gClient.Datasources.GetDataSources()
		require.NoError(t, err)

		var uids []string

		for _, item := range items.Payload {
			if item.Name == name {
				uids = append(uids, item.UID)
			}
		}

		require.Len(t, uids, 1)
	})

	It("replaces the datasource when .spec.datasource.uid changes", func() {
		gClient, err := grafanaclient.NewGeneratedGrafanaClient(testCtx, cl, externalGrafanaCr)
		require.NoError(t, err)

		ds := &v1beta1.GrafanaDatasource{
			Namespace: "default",
			Name:      "change-uid",
			Spec: v1beta1.GrafanaDatasourceSpec{
				GrafanaCommonSpec: v1beta1.GrafanaCommonSpec{InstanceSelector: selector},
				Datasource: &v1beta1.GrafanaDatasourceInternal{
					UID:    "change-uid-old",
					Name:   "change-uid-prometheus",
					Type:   "prometheus",
					Access: "proxy",
					URL:    "https://demo.promlabs.com",
				},
			},
		}

		err = cl.Create(testCtx, ds)
		require.NoError(t, err)

		r := GrafanaDatasourceReconciler{Client: cl, Scheme: cl.Scheme()}
		req := tk8s.GetRequest(t, ds)

		_, err = r.Reconcile(testCtx, req)
		require.NoError(t, err)

		_, err = gClient.Datasources.GetDataSourceByUID("change-uid-old") //nolint:errcheck
		require.NoError(t, err)

		err = cl.Get(testCtx, req.NamespacedName, ds)
		require.NoError(t, err)

		ds.Spec.Datasource.UID = "change-uid-new"
		err = cl.Update(testCtx, ds)
		require.NoError(t, err)

		// The first reconcile deletes the old datasource and requeues
		_, err = r.Reconcile(testCtx, req)
		require.NoError(t, err)

		_, err = gClient.Datasources.GetDataSourceByUID("change-uid-old") //nolint:errcheck
		require.Error(t, err)
		assert.True(t, IsErrorType[*datasources.GetDataSourceByUIDNotFound](err))

		_, err = r.Reconcile(testCtx, req)
		require.NoError(t, err)

		_, err = gClient.Datasources.GetDataSourceByUID("change-uid-new") //nolint:errcheck
		require.NoError(t, err)
	})
})

var _ = Describe("Datasource Reconciler: Provoke Conditions", func() {
	t := GinkgoT()

	tests := []struct {
		name    string
		meta    metav1.ObjectMeta
		spec    v1beta1.GrafanaDatasourceSpec
		want    metav1.Condition
		wantErr string
	}{
		{
			name: ".spec.suspend=true",
			meta: objectMetaSuspended,
			spec: v1beta1.GrafanaDatasourceSpec{
				GrafanaCommonSpec: commonSpecSuspended,
				Datasource:        &v1beta1.GrafanaDatasourceInternal{},
			},
			want: metav1.Condition{
				Type:   conditionSuspended,
				Reason: conditionReasonApplySuspended,
			},
		},
		{
			name: "GetScopedMatchingInstances returns empty list",
			meta: objectMetaNoMatchingInstances,
			spec: v1beta1.GrafanaDatasourceSpec{
				GrafanaCommonSpec: commonSpecNoMatchingInstances,
				Datasource:        &v1beta1.GrafanaDatasourceInternal{},
			},
			want: metav1.Condition{
				Type:   conditionNoMatchingInstance,
				Reason: conditionReasonEmptyAPIReply,
			},
			wantErr: ErrNoMatchingInstances.Error(),
		},
		{
			name: "Failed to apply to instance",
			meta: objectMetaApplyFailed,
			spec: v1beta1.GrafanaDatasourceSpec{
				GrafanaCommonSpec: commonSpecApplyFailed,
				Datasource:        &v1beta1.GrafanaDatasourceInternal{},
			},
			want: metav1.Condition{
				Type:   conditionDatasourceSynchronized,
				Reason: conditionReasonApplyFailed,
			},
			wantErr: LogMsgApplyErrors,
		},
		{
			name: "Referenced secret does not exist",
			meta: objectMetaInvalidSpec,
			spec: v1beta1.GrafanaDatasourceSpec{
				GrafanaCommonSpec: commonSpecInvalidSpec,
				Datasource:        &v1beta1.GrafanaDatasourceInternal{},
				ValuesFrom: []v1beta1.ValueFrom{{
					TargetPath: "secureJsonData.httpHeaderValue1",
					ValueFrom: v1beta1.ValueFromSource{
						SecretKeyRef: tk8s.GetSecretKeySelector(t, "non-existent-secret", "PROMETHEUS_TOKEN"),
					},
				}},
			},
			want: metav1.Condition{
				Type:   conditionInvalidSpec,
				Reason: conditionReasonInvalidModel,
			},
			wantErr: "building datasource model",
		},
		{
			name: "Successfully applied resource to instance",
			meta: objectMetaSynchronized,
			spec: v1beta1.GrafanaDatasourceSpec{
				GrafanaCommonSpec: commonSpecSynchronized,
				Datasource: &v1beta1.GrafanaDatasourceInternal{
					Name:   "synced-prometheus",
					Type:   "prometheus",
					Access: "proxy",
					URL:    "https://demo.promlabs.com",
				},
			},
			want: metav1.Condition{
				Type:   conditionDatasourceSynchronized,
				Reason: conditionReasonApplySuccessful,
			},
		},
	}

	for _, tt := range tests {
		It(tt.name, func() {
			cr := &v1beta1.GrafanaDatasource{
				ObjectMeta: tt.meta,
				Spec:       tt.spec,
			}

			r := &GrafanaDatasourceReconciler{Client: cl, Scheme: cl.Scheme()}

			reconcileAndValidateCondition(r, cr, tt.want, tt.wantErr)
		})
	}
})
