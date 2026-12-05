package controllers

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/grafana/grafana-operator/v5/api/v1beta1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	. "github.com/onsi/ginkgo/v2"
)

var _ = Describe("MuteTiming Reconciler: Provoke Conditions", func() {
	timeInterval := []*v1beta1.TimeInterval{
		{
			DaysOfMonth: []string{"1"},
			Location:    "Europe/Copenhagen",
			Times: []*v1beta1.TimeRange{
				{
					StartTime: "00:00",
					EndTime:   "02:00",
				},
			},
			Weekdays: []string{"sunday"},
		},
	}

	tests := []struct {
		name    string
		meta    metav1.ObjectMeta
		spec    v1beta1.GrafanaMuteTimingSpec
		want    metav1.Condition
		wantErr string
	}{
		{
			name: ".spec.suspend=true",
			meta: objectMetaSuspended,
			spec: v1beta1.GrafanaMuteTimingSpec{
				GrafanaCommonSpec: commonSpecSuspended,
				TimeIntervals:     timeInterval,
			},
			want: metav1.Condition{
				Type:   conditionSuspended,
				Reason: conditionReasonApplySuspended,
			},
		},
		{
			name: "GetScopedMatchingInstances returns empty list",
			meta: objectMetaNoMatchingInstances,
			spec: v1beta1.GrafanaMuteTimingSpec{
				GrafanaCommonSpec: commonSpecNoMatchingInstances,
				TimeIntervals:     timeInterval,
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
			spec: v1beta1.GrafanaMuteTimingSpec{
				GrafanaCommonSpec: commonSpecApplyFailed,
				TimeIntervals:     timeInterval,
			},
			want: metav1.Condition{
				Type:   conditionMuteTimingSynchronized,
				Reason: conditionReasonApplyFailed,
			},
			wantErr: LogMsgApplyErrors,
		},
		{
			name: "Successfully applied resource to instance",
			meta: objectMetaSynchronized,
			spec: v1beta1.GrafanaMuteTimingSpec{
				GrafanaCommonSpec: commonSpecSynchronized,
				Name:              "Synchronized",
				TimeIntervals:     timeInterval,
			},
			want: metav1.Condition{
				Type:   conditionMuteTimingSynchronized,
				Reason: conditionReasonApplySuccessful,
			},
		},
	}

	for _, tt := range tests {
		It(tt.name, func() {
			cr := &v1beta1.GrafanaMuteTiming{
				ObjectMeta: tt.meta,
				Spec:       tt.spec,
			}

			r := &GrafanaMuteTimingReconciler{Client: cl, Scheme: cl.Scheme()}

			reconcileAndValidateCondition(r, cr, tt.want, tt.wantErr)
		})
	}
})

func TestGrafanaMuteTimingReconcileWithInstance(t *testing.T) {
	tests := []struct {
		name       string
		getStatus  int
		wantMethod string
		wantErr    string
	}{
		{
			name:       "creates mute timing when not found",
			getStatus:  http.StatusNotFound,
			wantMethod: http.MethodPost,
		},
		{
			name:       "updates existing mute timing",
			getStatus:  http.StatusOK,
			wantMethod: http.MethodPut,
		},
		{
			name:      "does not write when lookup fails",
			getStatus: http.StatusInternalServerError,
			wantErr:   "getting mute timing by name",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var writes []string

			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("Content-Type", "application/json")

				switch req.Method {
				case http.MethodGet:
					w.WriteHeader(tt.getStatus)
				case http.MethodPost:
					writes = append(writes, req.Method)

					w.WriteHeader(http.StatusCreated)
				default:
					writes = append(writes, req.Method)

					w.WriteHeader(http.StatusAccepted)
				}

				fmt.Fprint(w, "{}")
			}))
			t.Cleanup(ts.Close)

			instance := &v1beta1.Grafana{
				Namespace: "default",
				Name:      "external",
				Spec: v1beta1.GrafanaSpec{
					External: &v1beta1.External{URL: ts.URL},
					Config: map[string]map[string]string{
						"security": {
							"admin_user":     "root",
							"admin_password": "secret",
						},
					},
				},
				Status: v1beta1.GrafanaStatus{AdminURL: ts.URL},
			}

			s := runtime.NewScheme()
			require.NoError(t, v1beta1.AddToScheme(s))

			cl := fake.NewClientBuilder().
				WithScheme(s).
				WithObjects(instance).
				WithStatusSubresource(instance).
				Build()

			cr := &v1beta1.GrafanaMuteTiming{
				Namespace: "default",
				Name:      "mute-timing",
				Spec:      v1beta1.GrafanaMuteTimingSpec{Name: "mute-timing"},
			}

			r := &GrafanaMuteTimingReconciler{Client: cl, Scheme: s}

			err := r.reconcileWithInstance(t.Context(), instance, cr)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				assert.Empty(t, writes)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, []string{tt.wantMethod}, writes)
		})
	}
}
