package parameter

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	forkcontracts "github.com/argoproj/argo-workflows/v4/hack/fork-contracts"
	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	wffake "github.com/argoproj/argo-workflows/v4/pkg/client/clientset/versioned/fake"
	"github.com/argoproj/argo-workflows/v4/server/auth"
	"github.com/argoproj/argo-workflows/v4/util/logging"
)

// TestForkContractParameterOptions pins the parameter option surface: the
// GET-only route, the label/value wire shape, the fail-closed authorization
// errors, and the absence of secret material in every response.
func TestForkContractParameterOptions(t *testing.T) {
	doc, err := forkcontracts.Load("parameter-options")
	require.NoError(t, err)

	template := func(annotation string) *wfv1.WorkflowTemplate {
		return &wfv1.WorkflowTemplate{
			ObjectMeta: metav1.ObjectMeta{Name: "job", Namespace: "argo", Annotations: map[string]string{annotationKey: annotation}},
			Spec:       wfv1.WorkflowSpec{Arguments: wfv1.Arguments{Parameters: []wfv1.Parameter{{Name: "region"}}}},
		}
	}
	const configMapAnnotation = `{"region":{"configMap":{"name":"catalog","key":"environments"},"itemsPath":"items","labelPath":"name","valuePath":"id"}}`
	const urlAnnotation = `{"region":{"url":"https://catalog.example.com/regions"}}`
	const secretAnnotation = `{"region":{"url":"https://catalog.example.com/regions","secret":{"name":"catalog-token","key":"token","header":"Authorization"}}}`

	run := func(t *testing.T, tc forkcontracts.Case) forkcontracts.Observation {
		t.Helper()
		handler := NewOptionsHandler(OptionsHandlerConfig{AllowedHosts: []string{"catalog.example.com"}})
		request := httptest.NewRequestWithContext(t.Context(), tc.Method, tc.Target, nil)
		var ctx context.Context
		switch tc.Setup {
		case "configmap", "configmap-direct":
			kube := fake.NewClientset(&corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: "catalog", Namespace: "argo"},
				Data: map[string]string{
					"environments": `{"items":[{"name":"Staging","id":"staging"},{"name":"Production","id":"production"}]}`,
					"token":        "server-token",
				},
			})
			ctx = context.WithValue(context.WithValue(logging.TestContext(t.Context()), auth.WfKey, wffake.NewClientset(template(configMapAnnotation))), auth.KubeKey, kube)
		case "url":
			ctx = context.WithValue(logging.TestContext(t.Context()), auth.WfKey, wffake.NewClientset(template(urlAnnotation)))
		case "secret":
			ctx = context.WithValue(logging.TestContext(t.Context()), auth.WfKey, wffake.NewClientset(template(secretAnnotation)))
		default:
			t.Fatalf("unknown setup %q", tc.Setup)
		}
		request = request.WithContext(ctx)
		recorder := httptest.NewRecorder()
		if tc.Setup == "configmap-direct" {
			handler.serveConfigMap(recorder, request, request.URL.Query().Get("configMapName"))
		} else {
			handler.ServeHTTP(recorder, request)
		}
		return forkcontracts.Observation{Status: recorder.Code, Header: recorder.Header(), Body: recorder.Body.Bytes()}
	}

	for _, tc := range doc.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			observation := run(t, tc)
			require.NoError(t, tc.Check(observation))
			require.NoError(t, forkcontracts.CheckExcluded(observation.Body, doc.ExcludedSensitive))
		})
	}
}
