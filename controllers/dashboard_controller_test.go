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
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
	"uuid"

	"github.com/go-openapi/strfmt"
	genapi "github.com/grafana/grafana-openapi-client-go/client"
	"github.com/grafana/grafana-openapi-client-go/client/dashboards"
	"github.com/grafana/grafana-openapi-client-go/client/provisioning"
	"github.com/grafana/grafana-openapi-client-go/models"
	"github.com/grafana/grafana-operator/v5/api/v1beta1"
	grafanaclient "github.com/grafana/grafana-operator/v5/controllers/client"
	"github.com/grafana/grafana-operator/v5/pkg/tk8s"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	. "github.com/onsi/ginkgo/v2"
)

var _ = Describe("Dashboard Reconciler: Provoke Conditions", func() {
	tests := []struct {
		name    string
		meta    metav1.ObjectMeta
		spec    v1beta1.GrafanaDashboardSpec
		want    metav1.Condition
		wantErr string
	}{
		{
			name: ".spec.suspend=true",
			meta: objectMetaSuspended,
			spec: v1beta1.GrafanaDashboardSpec{
				GrafanaCommonSpec:  commonSpecSuspended,
				GrafanaContentSpec: v1beta1.GrafanaContentSpec{JSON: "{}"},
			},
			want: metav1.Condition{
				Type:   conditionSuspended,
				Reason: conditionReasonApplySuspended,
			},
		},
		{
			name: "GetScopedMatchingInstances returns empty list",
			meta: objectMetaNoMatchingInstances,
			spec: v1beta1.GrafanaDashboardSpec{
				GrafanaCommonSpec:  commonSpecNoMatchingInstances,
				GrafanaContentSpec: v1beta1.GrafanaContentSpec{JSON: "{}"},
			},
			want: metav1.Condition{
				Type:   conditionNoMatchingInstance,
				Reason: conditionReasonEmptyAPIReply,
			},
		},
		{
			name: "Failed to apply to instance",
			meta: objectMetaApplyFailed,
			spec: v1beta1.GrafanaDashboardSpec{
				GrafanaCommonSpec:  commonSpecApplyFailed,
				GrafanaContentSpec: v1beta1.GrafanaContentSpec{JSON: "{}"},
			},
			want: metav1.Condition{
				Type:   conditionDashboardSynchronized,
				Reason: conditionReasonApplyFailed,
			},
			wantErr: LogMsgApplyErrors,
		},
		{
			name: "Invalid JSON",
			meta: objectMetaInvalidSpec,
			spec: v1beta1.GrafanaDashboardSpec{
				GrafanaCommonSpec:  commonSpecInvalidSpec,
				GrafanaContentSpec: v1beta1.GrafanaContentSpec{JSON: "{]"}, // Invalid json
			},
			want: metav1.Condition{
				Type:   conditionInvalidSpec,
				Reason: conditionReasonInvalidModelResolution,
			},
			wantErr: "resolving dashboard contents",
		},
		{
			name: "No model can be resolved, no model source is defined",
			meta: metav1.ObjectMeta{
				Namespace: "default",
				Name:      "invalid-spec-no-model-source",
			},
			spec: v1beta1.GrafanaDashboardSpec{
				GrafanaCommonSpec: commonSpecInvalidSpec,
			},
			want: metav1.Condition{
				Type:   conditionInvalidSpec,
				Reason: conditionReasonInvalidModelResolution,
			},
			wantErr: "resolving dashboard contents",
		},
		{
			name: "Invalid patch script",
			meta: metav1.ObjectMeta{Namespace: "default", Name: "invalid-patch-script"},
			spec: v1beta1.GrafanaDashboardSpec{
				GrafanaCommonSpec:  commonSpecInvalidSpec,
				GrafanaContentSpec: v1beta1.GrafanaContentSpec{JSON: "{}"},
				Patch: &v1beta1.Patch{
					Scripts: []string{".title=-"}, // incomplete, fails to parse
				},
			},
			want: metav1.Condition{
				Type:   conditionInvalidSpec,
				Reason: conditionReasonInvalidPatch,
			},
			wantErr: LogMsgParsingPatches,
		},
		{
			name: "Patch env references a missing secret",
			meta: metav1.ObjectMeta{Namespace: "default", Name: "invalid-patch-env"},
			spec: v1beta1.GrafanaDashboardSpec{
				GrafanaCommonSpec:  commonSpecInvalidSpec,
				GrafanaContentSpec: v1beta1.GrafanaContentSpec{JSON: "{}"},
				Patch: &v1beta1.Patch{
					Scripts: []string{"."},
					Env: []v1beta1.PatchEnvVar{
						{
							Name: "MISSING",
							ValueFrom: v1beta1.PatchValueFromSource{
								SecretKeyRef: &corev1.SecretKeySelector{
									Name: "does-not-exist",
									Key:  "value",
								},
							},
						},
					},
				},
			},
			want: metav1.Condition{
				Type:   conditionInvalidSpec,
				Reason: conditionReasonInvalidPatch,
			},
			wantErr: LogMsgResolvingPatchEnv,
		},
		{
			name: "Patch script fails at runtime",
			meta: metav1.ObjectMeta{Namespace: "default", Name: "invalid-patch-runtime"},
			spec: v1beta1.GrafanaDashboardSpec{
				GrafanaCommonSpec:  commonSpecInvalidSpec,
				GrafanaContentSpec: v1beta1.GrafanaContentSpec{JSON: "{}"},
				Patch: &v1beta1.Patch{
					Scripts: []string{`error("boom")`},
				},
			},
			want: metav1.Condition{
				Type:   conditionDashboardSynchronized,
				Reason: conditionReasonApplyFailed,
			},
			wantErr: LogMsgApplyingPatch,
		},
		{
			name: "v2 dashboard resource rejected: apiVersion at root",
			meta: metav1.ObjectMeta{
				Namespace: "default",
				Name:      "invalid-spec-v2-apiversion",
			},
			spec: v1beta1.GrafanaDashboardSpec{
				GrafanaCommonSpec: commonSpecInvalidSpec,
				GrafanaContentSpec: v1beta1.GrafanaContentSpec{
					JSON: `{"apiVersion":"dashboard.grafana.app/v2","kind":"Dashboard","metadata":{"name":"my-dashboard"},"spec":{}}`,
				},
			},
			want: metav1.Condition{
				Type:   conditionInvalidSpec,
				Reason: conditionReasonInvalidModelResolution,
			},
		},
		{
			name: "v2 dashboard resource rejected: kind at root",
			meta: metav1.ObjectMeta{
				Namespace: "default",
				Name:      "invalid-spec-v2-kind",
			},
			spec: v1beta1.GrafanaDashboardSpec{
				GrafanaCommonSpec: commonSpecInvalidSpec,
				GrafanaContentSpec: v1beta1.GrafanaContentSpec{
					JSON: `{"kind":"Dashboard","metadata":{"name":"my-dashboard"},"spec":{}}`,
				},
			},
			want: metav1.Condition{
				Type:   conditionInvalidSpec,
				Reason: conditionReasonInvalidModelResolution,
			},
		},
		{
			name: "Successfully applied resource to instance",
			meta: objectMetaSynchronized,
			spec: v1beta1.GrafanaDashboardSpec{
				GrafanaCommonSpec: commonSpecSynchronized,
				GrafanaContentSpec: v1beta1.GrafanaContentSpec{
					JSON: `{
							"title": "Minimal Dashboard",
							"links": []
						}`,
				},
			},
			want: metav1.Condition{
				Type:   conditionDashboardSynchronized,
				Reason: conditionReasonApplySuccessful,
			},
		},
		{
			name: "Successfully applied shared dashboard",
			meta: objectMetaSynchronized,
			spec: v1beta1.GrafanaDashboardSpec{
				GrafanaCommonSpec: commonSpecSynchronized,
				GrafanaContentSpec: v1beta1.GrafanaContentSpec{
					JSON: `{
							"title": "Minimal Dashboard With sharing",
							"links": []
						}`,
				},
				PublicSharing: &v1beta1.GrafanaDashboardPublicSharing{},
			},
			want: metav1.Condition{
				Type:   conditionDashboardSynchronized,
				Reason: conditionReasonApplySuccessful,
			},
		},
	}

	for _, tt := range tests {
		It(tt.name, func() {
			cr := &v1beta1.GrafanaDashboard{
				ObjectMeta: tt.meta,
				Spec:       tt.spec,
			}

			r := &GrafanaDashboardReconciler{Client: cl, Scheme: cl.Scheme()}

			reconcileAndValidateCondition(r, cr, tt.want, tt.wantErr)
		})
	}
})

var _ = Describe("Dashboard Reconciler", Ordered, func() {
	t := GinkgoT()

	const (
		uid       = "url-based-dashboard"
		title1    = "title1"
		title2    = "title2"
		endpoint1 = "/endpoint1"
		endpoint2 = "/endpoint2"
	)

	dash1 := fmt.Sprintf(`{ "title": "%s", "uid": "%s", "links": [] }`, title1, uid)
	dash2 := fmt.Sprintf(`{ "title": "%s", "uid": "%s", "links": [] }`, title2, uid)

	data := map[string]string{
		endpoint1: dash1,
		endpoint2: dash2,
	}

	mux := tk8s.GetJSONmux(t, data)

	ts := httptest.NewServer(mux)

	AfterAll(func() {
		ts.Close()
	})

	It("updates dashboard in Grafana upon .spec.url change", func() {
		gClient, err := grafanaclient.NewGeneratedGrafanaClient(testCtx, cl, externalGrafanaCr)
		require.NoError(t, err)

		cr := &v1beta1.GrafanaDashboard{
			Namespace: "default",
			Name:      "url-based-dashboard",
			Spec: v1beta1.GrafanaDashboardSpec{
				GrafanaCommonSpec: v1beta1.GrafanaCommonSpec{
					InstanceSelector: &metav1.LabelSelector{
						MatchLabels: externalGrafanaCr.GetLabels(),
					},
				},
			},
		}

		key := types.NamespacedName{
			Namespace: cr.Namespace,
			Name:      cr.Name,
		}

		r := &GrafanaDashboardReconciler{Client: cl, Scheme: cl.Scheme()}
		req := tk8s.GetRequest(t, cr)

		// First revision
		cr.Spec.URL = ts.URL + endpoint1

		err = cl.Create(testCtx, cr)
		require.NoError(t, err)

		_, err = r.Reconcile(testCtx, req)
		require.NoError(t, err)

		dash, err := gClient.Dashboards.GetDashboardByUID(uid)
		require.NoError(t, err)

		assert.Contains(t, dash.String(), title1)

		// Second revision
		cr = &v1beta1.GrafanaDashboard{}
		err = cl.Get(testCtx, key, cr)
		require.NoError(t, err)

		cr.Spec.URL = ts.URL + endpoint2

		err = cl.Update(testCtx, cr)
		require.NoError(t, err)

		_, err = r.Reconcile(testCtx, req)
		require.NoError(t, err)

		dash, err = gClient.Dashboards.GetDashboardByUID(uid)
		require.NoError(t, err)

		assert.NotContains(t, dash.String(), title1)
		assert.Contains(t, dash.String(), title2)

		// Cleanup
		err = cl.Delete(testCtx, cr)
		require.NoError(t, err)

		_, err = r.Reconcile(testCtx, req)
		require.NoError(t, err)
	})

	It("mitigates dashboard drift when it occurs", func() {
		gClient, err := grafanaclient.NewGeneratedGrafanaClient(testCtx, cl, externalGrafanaCr)
		require.NoError(t, err)

		cr := &v1beta1.GrafanaDashboard{
			Namespace: "default",
			Name:      "url-based-dashboard-drift",
			Spec: v1beta1.GrafanaDashboardSpec{
				GrafanaCommonSpec: v1beta1.GrafanaCommonSpec{
					InstanceSelector: &metav1.LabelSelector{
						MatchLabels: externalGrafanaCr.GetLabels(),
					},
				},
			},
		}

		// Make it long enough, so we can play with reconciliation
		cr.Spec.ResyncPeriod = &metav1.Duration{Duration: 5 * time.Minute}

		r := &GrafanaDashboardReconciler{Client: cl, Scheme: cl.Scheme()}
		req := tk8s.GetRequest(t, cr)

		// Create dashboard
		cr.Spec.URL = ts.URL + endpoint1

		err = cl.Create(testCtx, cr)
		require.NoError(t, err)

		_, err = r.Reconcile(testCtx, req)
		require.NoError(t, err)

		dash, err := gClient.Dashboards.GetDashboardByUID(uid)
		require.NoError(t, err)

		assert.Contains(t, dash.String(), title1)

		// Modify the dashboard to simulate remote drift
		model, ok := dash.GetPayload().Dashboard.(map[string]any)
		require.True(t, ok)

		model["title"] = title2

		_, err = gClient.Dashboards.PostDashboard( //nolint:errcheck
			&models.SaveDashboardCommand{
				Dashboard: model,
				FolderUID: dash.Payload.Meta.FolderUID,
				Overwrite: true,
			},
		)
		require.NoError(t, err)

		dash, err = gClient.Dashboards.GetDashboardByUID(uid)
		require.NoError(t, err)

		assert.Contains(t, dash.String(), title2) // Make sure the drift is there

		// Reconcile again to fix the drift
		_, err = r.Reconcile(testCtx, req)
		require.NoError(t, err)

		dash, err = gClient.Dashboards.GetDashboardByUID(uid)
		require.NoError(t, err)

		assert.Contains(t, dash.String(), title1) // Make sure the drift is gone now

		// Cleanup
		err = cl.Delete(testCtx, cr)
		require.NoError(t, err)

		_, err = r.Reconcile(testCtx, req)
		require.NoError(t, err)
	})

	It("applies a patch script to merge dashboard tags", func() {
		gClient, err := grafanaclient.NewGeneratedGrafanaClient(testCtx, cl, externalGrafanaCr)
		require.NoError(t, err)

		const patchedUID = "patched-tags-dashboard"

		cr := &v1beta1.GrafanaDashboard{
			Namespace: "default",
			Name:      patchedUID,
			Spec: v1beta1.GrafanaDashboardSpec{
				GrafanaCommonSpec: v1beta1.GrafanaCommonSpec{
					InstanceSelector: &metav1.LabelSelector{
						MatchLabels: externalGrafanaCr.GetLabels(),
					},
				},
				GrafanaContentSpec: v1beta1.GrafanaContentSpec{
					CustomUID: patchedUID,
					JSON:      `{ "title": "title", "tags": ["existing"], "links": [] }`,
				},
				Patch: &v1beta1.Patch{
					// Fetch existing tags, fallback to empty list,
					// append the override tag,
					// remove duplicates.
					Scripts: []string{`.tags = ((.tags // []) + ["override"] | unique)`},
				},
			},
		}

		r := &GrafanaDashboardReconciler{Client: cl, Scheme: cl.Scheme()}
		req := tk8s.GetRequest(t, cr)

		// Create Dashboard
		err = cl.Create(testCtx, cr)
		require.NoError(t, err)

		_, err = r.Reconcile(testCtx, req)
		require.NoError(t, err)

		dash, err := gClient.Dashboards.GetDashboardByUID(patchedUID)
		require.NoError(t, err)

		model, ok := dash.GetPayload().Dashboard.(map[string]any)
		require.True(t, ok)

		// Get tags, assert patch applied
		tags, ok := model["tags"].([]any)
		require.True(t, ok)
		assert.ElementsMatch(t, []any{"existing", "override"}, tags)

		// Cleanup
		err = cl.Delete(testCtx, cr)
		require.NoError(t, err)

		_, err = r.Reconcile(testCtx, req)
		require.NoError(t, err)
	})

	It("restores the uid field when modified by a patch", func() {
		gClient, err := grafanaclient.NewGeneratedGrafanaClient(testCtx, cl, externalGrafanaCr)
		require.NoError(t, err)

		const patchedUID = "patched-tags-dashboard"

		cr := &v1beta1.GrafanaDashboard{
			Namespace: "default",
			Name:      patchedUID,
			Spec: v1beta1.GrafanaDashboardSpec{
				GrafanaCommonSpec: v1beta1.GrafanaCommonSpec{
					InstanceSelector: &metav1.LabelSelector{
						MatchLabels: externalGrafanaCr.GetLabels(),
					},
				},
				GrafanaContentSpec: v1beta1.GrafanaContentSpec{
					CustomUID: patchedUID,
					JSON:      `{ "title": "title", "tags": ["existing"], "links": [] }`,
				},
				Patch: &v1beta1.Patch{
					// Replace "uid"
					Scripts: []string{`.uid = "patched"`},
				},
			},
		}

		r := &GrafanaDashboardReconciler{Client: cl, Scheme: cl.Scheme()}
		req := tk8s.GetRequest(t, cr)

		// Create Dashboard
		err = cl.Create(testCtx, cr)
		require.NoError(t, err)

		_, err = r.Reconcile(testCtx, req)
		require.NoError(t, err)

		// Still exists by original uid, since the patch to "uid" is reverted
		dash, err := gClient.Dashboards.GetDashboardByUID(patchedUID)
		require.NoError(t, err)
		assert.NotNil(t, dash)

		// Cleanup
		err = cl.Delete(testCtx, cr)
		require.NoError(t, err)

		_, err = r.Reconcile(testCtx, req)
		require.NoError(t, err)
	})
})

var _ = Describe("Dashboard Reconciler", Ordered, func() {
	t := GinkgoT()

	const uid = "has-public-dashboard"

	It("reconciles drift of publicDashboard", func() {
		gClient, err := grafanaclient.NewGeneratedGrafanaClient(testCtx, cl, externalGrafanaCr)
		require.NoError(t, err)

		cr := &v1beta1.GrafanaDashboard{
			Namespace: "default",
			Name:      "updates-shared-dashboard",
			Spec: v1beta1.GrafanaDashboardSpec{
				GrafanaCommonSpec: v1beta1.GrafanaCommonSpec{
					InstanceSelector: &metav1.LabelSelector{
						MatchLabels: externalGrafanaCr.GetLabels(),
					},
				},
				GrafanaContentSpec: v1beta1.GrafanaContentSpec{
					CustomUID: uid,
					JSON:      `{ "title": "title", "links": [] }`,
				},
				PublicSharing: &v1beta1.GrafanaDashboardPublicSharing{},
			},
		}

		r := &GrafanaDashboardReconciler{Client: cl, Scheme: cl.Scheme()}
		req := tk8s.GetRequest(t, cr)

		// Create dashboard
		err = cl.Create(testCtx, cr)
		require.NoError(t, err)

		_, err = r.Reconcile(testCtx, req)
		require.NoError(t, err)

		// Create dashboard
		err = cl.Get(testCtx, req.NamespacedName, cr)
		require.NoError(t, err)

		dash, err := gClient.Dashboards.GetDashboardByUID(uid)
		require.NoError(t, err)
		assert.NotNil(t, dash)

		remoteDTO, err := gClient.Dashboards.GetPublicDashboard(uid)
		require.NoError(t, err)
		assert.NotNil(t, remoteDTO)
		assert.NotNil(t, remoteDTO.Payload)

		metaUID, err := uuid.Parse(string(cr.UID))
		require.NoError(t, err)

		tokenUUID := fmt.Sprintf("%x", metaUID[:])

		expectedDTO := &models.PublicDashboardDTO{
			UID:                  string(cr.UID),
			AccessToken:          tokenUUID,
			IsEnabled:            new(true),
			TimeSelectionEnabled: new(false),
			AnnotationsEnabled:   new(false),
		}

		matches, recreate := r.publicSharingMatchesStateInGrafana(cr, expectedDTO, remoteDTO)
		assert.True(t, matches)
		assert.False(t, recreate)

		// Invert all booleans and update ignored field UID
		_, err = gClient.Dashboards.UpdatePublicDashboard(&dashboards.UpdatePublicDashboardParams{ //nolint:errcheck
			Body: &models.PublicDashboardDTO{
				UID:                  "ignored-by-grafana",
				IsEnabled:            new(false),
				AnnotationsEnabled:   new(true),
				TimeSelectionEnabled: new(true),
			},
			DashboardUID: uid,
			UID:          string(cr.UID),
		})
		require.NoError(t, err)

		// Make sure the drift is there
		remoteDTO, err = gClient.Dashboards.GetPublicDashboard(uid)
		require.NoError(t, err)
		assert.NotNil(t, remoteDTO)
		assert.NotNil(t, remoteDTO.Payload)

		// Should not match
		// Recreate is unnecessary as only mutable fields changed (UID ignored).
		matches, recreate = r.publicSharingMatchesStateInGrafana(cr, expectedDTO, remoteDTO)
		assert.False(t, matches)
		assert.False(t, recreate)

		// Reconcile again to fix the drift
		_, err = r.Reconcile(testCtx, req)
		require.NoError(t, err)

		// Make sure the drift is gone now
		remoteDTO, err = gClient.Dashboards.GetPublicDashboard(uid)
		require.NoError(t, err)
		assert.NotNil(t, remoteDTO)
		assert.NotNil(t, remoteDTO.Payload)

		matches, _ = r.publicSharingMatchesStateInGrafana(cr, expectedDTO, remoteDTO)
		assert.True(t, matches)
		assert.False(t, recreate)

		// Cleanup
		err = cl.Delete(testCtx, cr)
		require.NoError(t, err)

		_, err = r.Reconcile(testCtx, req)
		require.NoError(t, err)
	})
})

func TestGrafanaDashboardReconcilerGetRemoteDashboard(t *testing.T) {
	const (
		uid       = "myuid"
		otherUID  = "otheruid"
		title     = "title"
		folderUID = "folder"
	)

	hit := func(uid, title, folderUID string) *models.Hit {
		return &models.Hit{UID: uid, Title: title, FolderUID: folderUID}
	}

	tests := []struct {
		name string
		// uid -> status code returned by GET /api/dashboards/uid/<uid>
		dashboards map[string]int
		// hits returned by GET /api/search, nil fails the request
		search        []*models.Hit
		searchByTitle bool
		wantUID       string
		wantErr       bool
		wantRequests  []string
	}{
		{
			name:          "found by uid without searching",
			dashboards:    map[string]int{uid: http.StatusOK},
			search:        []*models.Hit{hit(otherUID, title, folderUID), hit(uid, title, folderUID)},
			searchByTitle: true,
			wantUID:       uid,
			wantRequests:  []string{"/api/dashboards/uid/" + uid},
		},
		{
			name:          "falls back to search by title in folder",
			dashboards:    map[string]int{otherUID: http.StatusOK},
			search:        []*models.Hit{hit("unrelated", title, "elsewhere"), hit(otherUID, title, folderUID)},
			searchByTitle: true,
			wantUID:       otherUID,
			wantRequests:  []string{"/api/dashboards/uid/" + uid, "/api/search", "/api/dashboards/uid/" + otherUID},
		},
		{
			name:          "not found by uid or search",
			search:        []*models.Hit{hit("unrelated", title, "elsewhere"), hit("unrelated2", "other title", folderUID)},
			searchByTitle: true,
			wantRequests:  []string{"/api/dashboards/uid/" + uid, "/api/search"},
		},
		{
			name:          "search hit removed before it is fetched",
			search:        []*models.Hit{hit(otherUID, title, folderUID)},
			searchByTitle: true,
			wantRequests:  []string{"/api/dashboards/uid/" + uid, "/api/search", "/api/dashboards/uid/" + otherUID},
		},
		{
			name:         "not found by uid with search disabled",
			search:       []*models.Hit{hit(otherUID, title, folderUID)},
			wantRequests: []string{"/api/dashboards/uid/" + uid},
		},
		{
			name:          "error fetching by uid does not trigger search",
			dashboards:    map[string]int{uid: http.StatusInternalServerError},
			search:        []*models.Hit{hit(otherUID, title, folderUID)},
			searchByTitle: true,
			wantErr:       true,
			wantRequests:  []string{"/api/dashboards/uid/" + uid},
		},
		{
			name:          "error searching",
			searchByTitle: true,
			wantErr:       true,
			wantRequests:  []string{"/api/dashboards/uid/" + uid, "/api/search"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var requests []string

			writeJSON := func(w http.ResponseWriter, status int, body any) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				assert.NoError(t, json.NewEncoder(w).Encode(body))
			}

			mux := http.NewServeMux()

			mux.HandleFunc("GET /api/dashboards/uid/{uid}", func(w http.ResponseWriter, req *http.Request) {
				requests = append(requests, req.URL.Path)

				status, ok := tt.dashboards[req.PathValue("uid")]
				if !ok {
					status = http.StatusNotFound
				}

				if status != http.StatusOK {
					writeJSON(w, status, map[string]string{"message": http.StatusText(status)})
					return
				}

				writeJSON(w, status, models.DashboardFullWithMeta{
					Dashboard: map[string]any{"uid": req.PathValue("uid"), "title": title},
					Meta:      &models.DashboardMeta{FolderUID: folderUID},
				})
			})

			mux.HandleFunc("GET /api/search", func(w http.ResponseWriter, req *http.Request) {
				requests = append(requests, req.URL.Path)

				if tt.search == nil {
					writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "search failed"})
					return
				}

				writeJSON(w, http.StatusOK, tt.search)
			})

			ts := httptest.NewServer(mux)
			defer ts.Close()

			gClient := genapi.NewHTTPClientWithConfig(nil, &genapi.TransportConfig{
				Schemes:  []string{"http"},
				BasePath: "/api",
				Host:     ts.Listener.Addr().String(),
			})

			r := &GrafanaDashboardReconciler{}

			gotUID, got, err := r.getRemoteDashboard(gClient, uid, title, folderUID, tt.searchByTitle)

			assert.Equal(t, tt.wantRequests, requests)
			assert.Equal(t, tt.wantUID, gotUID)

			if tt.wantErr {
				require.Error(t, err)
				assert.Nil(t, got)

				return
			}

			require.NoError(t, err)

			if tt.wantUID == "" {
				assert.Nil(t, got)
				return
			}

			require.NotNil(t, got)
			assert.Equal(t, folderUID, got.Payload.Meta.FolderUID)
		})
	}
}

func TestGrafanaDashboardReconcilerMatchesStateInGrafana(t *testing.T) {
	const uid = "myuid"

	tests := []struct {
		name   string
		exists bool
		title1 string
		title2 string
		want   bool
	}{
		{
			name:   "doesn't exist",
			exists: false,
			title1: "title",
			title2: "title",
			want:   false,
		},
		{
			name:   "remote drift",
			exists: true,
			title1: "title",
			title2: "different-title",
			want:   false,
		},
		{
			name:   "no drift",
			exists: true,
			title1: "title",
			title2: "title",
			want:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dash1 := map[string]any{
				"uid":   uid,
				"title": tt.title1,
			}

			dash2 := &dashboards.GetDashboardByUIDOK{
				Payload: &models.DashboardFullWithMeta{
					Dashboard: map[string]any{
						"uid":   uid,
						"title": tt.title2,
					},
				},
			}

			r := &GrafanaDashboardReconciler{}

			got, err := r.matchesStateInGrafana(tt.exists, dash1, dash2)
			require.NoError(t, err)

			assert.Equal(t, tt.want, got)
		})
	}

	t.Run("remote dashboard is not a valid object", func(t *testing.T) {
		dash1 := map[string]any{
			"uid":   uid,
			"title": "title",
		}

		dash2 := &dashboards.GetDashboardByUIDOK{
			Payload: &models.DashboardFullWithMeta{
				Dashboard: nil,
			},
		}

		r := &GrafanaDashboardReconciler{}

		got, err := r.matchesStateInGrafana(true, dash1, dash2)
		require.ErrorContains(t, err, "remote dashboard is not a valid object")

		assert.False(t, got)
	})
}

func TestGrafanaDashboardReconcilerMatchesStateInGrafanaAfterPatch(t *testing.T) {
	const original = `{"uid":"myuid","title":"title","schemaVersion":39,"panels":[{"id":1,"gridPos":{"h":8.5}}]}`

	tests := []struct {
		name   string
		patch  string
		remote string
		want   bool
	}{
		{
			name:  "integer arithmetic",
			patch: `.schemaVersion = (.panels | length) + 1`,
			want:  true,
		},
		{
			name:  "nested integer literal",
			patch: `.panels[0].gridPos.h = 4`,
			want:  true,
		},
		{
			name:  "integer beyond int64",
			patch: `.schemaVersion = 10000000000000000000000`,
			want:  true,
		},
		{
			name:   "remote drift on patched number",
			patch:  `.schemaVersion = 40`,
			remote: `{"uid":"myuid","title":"title","schemaVersion":41,"panels":[{"id":1,"gridPos":{"h":8.5}}]}`,
			want:   false,
		},
		{
			name:   "remote holds number as string",
			patch:  `.schemaVersion = 40`,
			remote: `{"uid":"myuid","title":"title","schemaVersion":"40","panels":[{"id":1,"gridPos":{"h":8.5}}]}`,
			want:   false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var model map[string]any
			require.NoError(t, json.Unmarshal([]byte(original), &model))

			patches, err := ParsePatches(&v1beta1.Patch{Scripts: []string{tt.patch}})
			require.NoError(t, err)

			model, err = ApplyPatch(patches, model, nil)
			require.NoError(t, err)

			// Without drift, Grafana returns what was posted
			remote := []byte(tt.remote)
			if tt.remote == "" {
				remote, err = json.Marshal(model)
				require.NoError(t, err)
			}

			var remoteModel map[string]any
			require.NoError(t, json.Unmarshal(remote, &remoteModel))

			r := &GrafanaDashboardReconciler{}

			got, err := r.matchesStateInGrafana(true, model, &dashboards.GetDashboardByUIDOK{
				Payload: &models.DashboardFullWithMeta{Dashboard: remoteModel},
			})
			require.NoError(t, err)

			assert.Equal(t, tt.want, got)
		})
	}
}

func TestGrafanaDashboardReconcilerPublicDashboardMatchesStateInGrafana(t *testing.T) {
	uid := uuid.New().String()

	defaultPublicDashboard := dashboards.GetPublicDashboardOK{
		Payload: &models.PublicDashboard{
			UID:                  uid,
			AccessToken:          uid,
			IsEnabled:            true,
			AnnotationsEnabled:   false,
			TimeSelectionEnabled: false,
		},
	}

	tests := []struct {
		name         string
		changes      *models.PublicDashboardDTO
		annotations  map[string]string
		wantMatch    bool
		wantRecreate bool
	}{
		{
			name: "no drift",
			changes: &models.PublicDashboardDTO{
				UID:                  uid,
				AccessToken:          uid,
				AnnotationsEnabled:   new(false),
				IsEnabled:            new(true),
				TimeSelectionEnabled: new(false),
			},
			wantMatch:    true,
			wantRecreate: false,
		},
		{
			name: "mutable fields trigger update",
			changes: &models.PublicDashboardDTO{
				UID:                  uid,
				AccessToken:          uid,
				IsEnabled:            new(false),
				AnnotationsEnabled:   new(true),
				TimeSelectionEnabled: new(true),
			},
			wantMatch:    false,
			wantRecreate: false,
		},
		{
			// In case the cr is recreated without running the finalizer or EtcD state is lost, we need to recover
			name: "UID changes should recreate",
			changes: &models.PublicDashboardDTO{
				UID:                  "changed-uid",
				AccessToken:          uid,
				IsEnabled:            new(true),
				AnnotationsEnabled:   new(false),
				TimeSelectionEnabled: new(false),
			},
			wantMatch:    false,
			wantRecreate: true,
		},
		{
			name: "AccessToken changes should recreate",
			changes: &models.PublicDashboardDTO{
				UID:                  uid,
				AccessToken:          uuid.New().String(),
				IsEnabled:            new(true),
				AnnotationsEnabled:   new(false),
				TimeSelectionEnabled: new(false),
			},
			wantMatch:    false,
			wantRecreate: true,
		},
		{
			name: "status annotation is empty",
			changes: &models.PublicDashboardDTO{
				UID:                  uid,
				AccessToken:          uid,
				IsEnabled:            new(true),
				AnnotationsEnabled:   new(false),
				TimeSelectionEnabled: new(false),
			},
			annotations:  map[string]string{annotationSyncedPublicSharing: ""},
			wantMatch:    false,
			wantRecreate: true,
		},
		{
			name: "status annotation does not match",
			changes: &models.PublicDashboardDTO{
				UID:                  uid,
				AccessToken:          uid,
				IsEnabled:            new(true),
				AnnotationsEnabled:   new(false),
				TimeSelectionEnabled: new(false),
			},
			annotations:  map[string]string{annotationSyncedPublicSharing: uuid.New().String()},
			wantMatch:    false,
			wantRecreate: true,
		},
		{
			name: "status annotation matches uid",
			changes: &models.PublicDashboardDTO{
				UID:                  uid,
				AccessToken:          uid,
				IsEnabled:            new(true),
				AnnotationsEnabled:   new(false),
				TimeSelectionEnabled: new(false),
			},
			annotations:  map[string]string{annotationSyncedPublicSharing: uid},
			wantMatch:    true,
			wantRecreate: false,
		},
	}

	cr := &v1beta1.GrafanaDashboard{}
	r := &GrafanaDashboardReconciler{}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cr.Annotations = tt.annotations

			matches, recreate := r.publicSharingMatchesStateInGrafana(cr, tt.changes, &defaultPublicDashboard)
			assert.Equal(t, tt.wantMatch, matches, "'matches' did not match 'wantMatches'")
			assert.Equal(t, tt.wantRecreate, recreate, "'recreate' did not match 'wantRecreate'")
		})
	}

	t.Run("remote model is nil", func(t *testing.T) {
		matches, recreate := r.publicSharingMatchesStateInGrafana(cr, &models.PublicDashboardDTO{UID: uid, AccessToken: uid}, nil)
		assert.False(t, matches)
		assert.True(t, recreate)
	})
}

var _ = Describe("Dashboard Reconciler: auto-created folder cleanup", func() {
	t := GinkgoT()

	tests := []struct {
		name string
		// populate adds content other than dashboards to the folder
		populate   func(gClient *genapi.GrafanaHTTPAPI, folderUID string)
		wantFolder bool
	}{
		{
			name:       "removes the folder when it is empty",
			populate:   func(*genapi.GrafanaHTTPAPI, string) {},
			wantFolder: false,
		},
		{
			name: "keeps a folder containing a library panel",
			populate: func(gClient *genapi.GrafanaHTTPAPI, folderUID string) {
				_, err := gClient.LibraryElements.CreateLibraryElement(&models.CreateLibraryElementCommand{ //nolint:errcheck
					FolderUID: folderUID,
					Kind:      int64(libraryElementTypePanel),
					Model:     map[string]any{"type": "text", "title": "panel"},
					Name:      "panel-in-" + folderUID,
				})
				require.NoError(t, err)
			},
			wantFolder: true,
		},
		{
			name: "keeps a folder containing an alert rule",
			populate: func(gClient *genapi.GrafanaHTTPAPI, folderUID string) {
				rule := &models.ProvisionedAlertRule{
					Title:        new("rule-in-" + folderUID),
					RuleGroup:    new("group"),
					FolderUID:    &folderUID,
					OrgID:        new(int64(1)),
					Condition:    new("A"),
					ExecErrState: new("KeepLast"),
					NoDataState:  new("OK"),
					For:          new(strfmt.Duration(time.Minute)),
					Data: []*models.AlertQuery{
						{
							RefID:         "A",
							DatasourceUID: "__expr__",
							Model:         map[string]any{"type": "math", "expression": "1"},
						},
					},
				}

				_, err := gClient.Provisioning.PostAlertRule(provisioning.NewPostAlertRuleParams().WithBody(rule)) //nolint:errcheck
				require.NoError(t, err)
			},
			wantFolder: true,
		},
	}

	for i, tt := range tests {
		It(tt.name, func() {
			gClient, err := grafanaclient.NewGeneratedGrafanaClient(testCtx, cl, externalGrafanaCr)
			require.NoError(t, err)

			name := fmt.Sprintf("folder-cleanup-%d", i)

			cr := &v1beta1.GrafanaDashboard{
				Namespace: "default",
				Name:      name,
				Spec: v1beta1.GrafanaDashboardSpec{
					GrafanaCommonSpec: v1beta1.GrafanaCommonSpec{
						InstanceSelector: &metav1.LabelSelector{
							MatchLabels: externalGrafanaCr.GetLabels(),
						},
					},
					GrafanaContentSpec: v1beta1.GrafanaContentSpec{
						CustomUID: name,
						JSON:      `{ "title": "title", "links": [] }`,
					},
					FolderTitle: name,
				},
			}

			r := &GrafanaDashboardReconciler{Client: cl, Scheme: cl.Scheme()}
			req := tk8s.GetRequest(t, cr)

			err = cl.Create(testCtx, cr)
			require.NoError(t, err)

			_, err = r.Reconcile(testCtx, req)
			require.NoError(t, err)

			exists, folderUID, err := r.GetFolderUID(gClient, name)
			require.NoError(t, err)
			require.True(t, exists)

			tt.populate(gClient, folderUID)

			err = cl.Delete(testCtx, cr)
			require.NoError(t, err)

			_, err = r.Reconcile(testCtx, req)
			require.NoError(t, err)

			err = cl.Get(testCtx, req.NamespacedName, cr)
			assert.True(t, apierrors.IsNotFound(err), "finalizer was not removed: %v", err)

			exists, _, err = r.GetFolderUID(gClient, name)
			require.NoError(t, err)
			assert.Equal(t, tt.wantFolder, exists)
		})
	}
})

func TestGrafanaDashboardReconcilerDeleteFolderIfEmpty(t *testing.T) {
	const (
		noDashboards    = `[]`
		noLibraryPanels = `{"result":{"totalCount":0,"elements":[]}}`
	)

	tests := []struct {
		name          string
		search        string
		libraryPanels string
		libraryStatus int
		deleteStatus  int
		wantStatus    int
		wantDelete    bool
		wantErr       bool
	}{
		{
			name:          "empty folder is deleted",
			search:        noDashboards,
			libraryPanels: noLibraryPanels,
			deleteStatus:  http.StatusOK,
			wantStatus:    http.StatusOK,
			wantDelete:    true,
		},
		{
			name:       "folder with dashboards is kept",
			search:     `[{"uid":"dash","title":"dash","type":"dash-db"}]`,
			wantStatus: http.StatusLocked,
		},
		{
			name:          "folder with library panels is kept",
			search:        noDashboards,
			libraryPanels: `{"result":{"totalCount":2,"elements":[{"uid":"panel"}]}}`,
			wantStatus:    http.StatusLocked,
		},
		{
			name:          "listing library panels fails",
			search:        noDashboards,
			libraryStatus: http.StatusInternalServerError,
			wantStatus:    http.StatusInternalServerError,
			wantErr:       true,
		},
		{
			name:          "folder rejected as not empty is kept",
			search:        noDashboards,
			libraryPanels: noLibraryPanels,
			deleteStatus:  http.StatusBadRequest,
			wantStatus:    http.StatusLocked,
			wantDelete:    true,
		},
		{
			name:          "folder already gone",
			search:        noDashboards,
			libraryPanels: noLibraryPanels,
			deleteStatus:  http.StatusNotFound,
			wantStatus:    http.StatusOK,
			wantDelete:    true,
		},
		{
			name:          "forbidden delete fails",
			search:        noDashboards,
			libraryPanels: noLibraryPanels,
			deleteStatus:  http.StatusForbidden,
			wantStatus:    http.StatusInternalServerError,
			wantDelete:    true,
			wantErr:       true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			deleteCalled := false

			respond := func(w http.ResponseWriter, status int, body string) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				fmt.Fprint(w, body)
			}

			mux := http.NewServeMux()
			mux.HandleFunc("GET /api/search", func(w http.ResponseWriter, _ *http.Request) {
				respond(w, http.StatusOK, tt.search)
			})
			mux.HandleFunc("GET /api/library-elements", func(w http.ResponseWriter, req *http.Request) {
				assert.Equal(t, "folder", req.URL.Query().Get("folderFilterUIDs"))

				if tt.libraryStatus != 0 {
					respond(w, tt.libraryStatus, `{"message":"failed"}`)
					return
				}

				respond(w, http.StatusOK, tt.libraryPanels)
			})
			mux.HandleFunc("DELETE /api/folders/folder", func(w http.ResponseWriter, req *http.Request) {
				deleteCalled = true

				assert.Empty(t, req.URL.Query().Get("forceDeleteRules"))
				respond(w, tt.deleteStatus, `{"message":"response"}`)
			})

			ts := httptest.NewServer(mux)
			defer ts.Close()

			gClient := genapi.NewHTTPClientWithConfig(nil, &genapi.TransportConfig{
				Host:     ts.Listener.Addr().String(),
				BasePath: "/api",
				Schemes:  []string{"http"},
			})

			r := &GrafanaDashboardReconciler{}

			got, err := r.DeleteFolderIfEmpty(gClient, "folder")
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}

			assert.Equal(t, tt.wantStatus, got.StatusCode)
			assert.Equal(t, tt.wantDelete, deleteCalled)
		})
	}
}
