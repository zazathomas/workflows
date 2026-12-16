package workflow

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/rand"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"

	"github.com/argoproj/argo-workflows/v4/persist/sqldb"
	"github.com/argoproj/argo-workflows/v4/persist/sqldb/mocks"
	workflowpkg "github.com/argoproj/argo-workflows/v4/pkg/apiclient/workflow"
	"github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/argoproj/argo-workflows/v4/pkg/client/clientset/versioned"
	v1alpha "github.com/argoproj/argo-workflows/v4/pkg/client/clientset/versioned/fake"
	"github.com/argoproj/argo-workflows/v4/server/auth"
	"github.com/argoproj/argo-workflows/v4/server/auth/types"
	"github.com/argoproj/argo-workflows/v4/server/clusterworkflowtemplate"
	sutils "github.com/argoproj/argo-workflows/v4/server/utils"
	"github.com/argoproj/argo-workflows/v4/server/workflow/store"
	"github.com/argoproj/argo-workflows/v4/server/workflowtemplate"
	"github.com/argoproj/argo-workflows/v4/util"
	"github.com/argoproj/argo-workflows/v4/util/instanceid"
	"github.com/argoproj/argo-workflows/v4/util/logging"
	"github.com/argoproj/argo-workflows/v4/workflow/artifactrepositories"
	armocks "github.com/argoproj/argo-workflows/v4/workflow/artifactrepositories/mocks"
	"github.com/argoproj/argo-workflows/v4/workflow/common"
	"github.com/argoproj/argo-workflows/v4/workflow/creator"
)

const unlabelled = `{
  "apiVersion": "argoproj.io/v1alpha1",
  "kind": "Workflow",
  "metadata": {
    "namespace": "workflows",
    "name": "unlabelled",
    "labels": {
      "workflows.argoproj.io/phase": "Failed"
    }
  },
  "spec": {
    "entrypoint": "whalesay",
    "templates": [
      {
        "container": {
          "image": "docker/whalesay:latest"
        },
        "name": "whalesay"
      }
    ]
  },
  "status": {
    "phase": "Failed"
  }
}
`

const wf1 = `
{
    "apiVersion": "argoproj.io/v1alpha1",
    "kind": "Workflow",
    "metadata": {
        "creationTimestamp": "2019-12-13T23:36:32Z",
        "generateName": "hello-world-",
        "generation": 5,
        "labels": {
            "workflows.argoproj.io/controller-instanceid": "my-instanceid",
            "workflows.argoproj.io/completed": "true",
            "workflows.argoproj.io/phase": "Succeeded"
        },
        "name": "hello-world-9tql2",
        "namespace": "workflows",
        "resourceVersion": "53020772",
        "selfLink": "/apis/argoproj.io/v1alpha1/namespaces/workflows/workflows/hello-world-9tql2",
        "uid": "6522aff1-1e01-11ea-b443-42010aa80075"
    },
    "spec": {
        "entrypoint": "whalesay",
        "templates": [
            {
                "container": {
                    "args": [
                        "hello world"
                    ],
                    "command": [
                        "cowsay"
                    ],
                    "image": "docker/whalesay:latest",
                    "name": "",
                    "resources": {}
                },
                "inputs": {},
                "metadata": {},
                "name": "whalesay",
                "outputs": {}
            }
        ]
    },
    "status": {
        "finishedAt": "2019-12-13T23:36:40Z",
        "nodes": {
            "hello-world-9tql2": {
                "displayName": "hello-world-9tql2",
                "finishedAt": "2019-12-13T23:36:39Z",
                "id": "hello-world-9tql2",
                "name": "hello-world-9tql2",
                "phase": "Succeeded",
                "startedAt": "2019-12-13T23:36:32Z",
                "templateName": "whalesay",
                "type": "Pod"
            }
        },
        "phase": "Succeeded",
        "startedAt": "2019-12-13T23:36:32Z"
    }
}
`

const wf2 = `
{
    "apiVersion": "argoproj.io/v1alpha1",
    "kind": "Workflow",
    "metadata": {
        "creationTimestamp": "2019-12-13T19:12:55Z",
        "generateName": "hello-world-",
        "generation": 5,
        "labels": {
            "workflows.argoproj.io/controller-instanceid": "my-instanceid",
            "workflows.argoproj.io/completed": "true",
            "workflows.argoproj.io/phase": "Succeeded"
        },
        "name": "hello-world-b6h5m",
        "namespace": "workflows",
        "resourceVersion": "52919656",
        "selfLink": "/apis/argoproj.io/v1alpha1/namespaces/workflows/workflows/hello-world-b6h5m",
        "uid": "91066a6c-1ddc-11ea-b443-42010aa80074"
    },
    "spec": {

        "entrypoint": "whalesay",
        "templates": [
            {

                "container": {
                    "args": [
                        "hello world"
                    ],
                    "command": [
                        "cowsay"
                    ],
                    "image": "docker/whalesay:latest",
                    "name": "",
                    "resources": {}
                },
                "inputs": {},
                "metadata": {},
                "name": "whalesay",
                "outputs": {}
            }
        ]
    },
    "status": {
        "finishedAt": "2019-12-13T19:12:59Z",
        "nodes": {
            "hello-world-b6h5m": {
                "displayName": "hello-world-b6h5m",
                "finishedAt": "2019-12-13T19:12:58Z",
                "id": "hello-world-b6h5m",
                "name": "hello-world-b6h5m",
                "phase": "Succeeded",
                "startedAt": "2019-12-13T19:12:55Z",
                "templateName": "whalesay",
                "type": "Pod"
            }
        },
        "phase": "Succeeded",
        "startedAt": "2019-12-13T19:12:55Z"
    }
}
`

const wf3 = `
{
    "apiVersion": "argoproj.io/v1alpha1",
    "kind": "Workflow",
    "metadata": {
        "creationTimestamp": "2019-12-13T23:36:32Z",
        "generateName": "hello-world-",
        "generation": 5,
        "labels": {
            "workflows.argoproj.io/controller-instanceid": "my-instanceid",
            "workflows.argoproj.io/completed": "true",
            "workflows.argoproj.io/phase": "Succeeded"
        },
        "name": "hello-world-9tql2-test",
        "namespace": "test",
        "resourceVersion": "53020772",
        "selfLink": "/apis/argoproj.io/v1alpha1/namespaces/workflows/workflows/hello-world-9tql2",
        "uid": "6522aff1-1e01-11ea-b443-42010aa80074"
    },
    "spec": {

        "entrypoint": "whalesay",
        "templates": [
            {

                "container": {
                    "args": [
                        "hello world"
                    ],
                    "command": [
                        "cowsay"
                    ],
                    "image": "docker/whalesay:latest",
                    "name": "",
                    "resources": {}
                },
                "inputs": {},
                "metadata": {},
                "name": "whalesay",
                "outputs": {}
            }
        ]
    },
    "status": {
        "finishedAt": "2019-12-13T23:36:40Z",
        "nodes": {
            "hello-world-9tql2": {
                "displayName": "hello-world-9tql2",
                "finishedAt": "2019-12-13T23:36:39Z",
                "id": "hello-world-9tql2",
                "name": "hello-world-9tql2",
                "phase": "Succeeded",
                "startedAt": "2019-12-13T23:36:32Z",
                "templateName": "whalesay",
                "type": "Pod"
            }
        },
        "phase": "Succeeded",
        "startedAt": "2019-12-13T23:36:32Z"
    }
}
`

const wf4 = `
{
    "apiVersion": "argoproj.io/v1alpha1",
    "kind": "Workflow",
    "metadata": {
        "creationTimestamp": "2019-12-13T19:12:55Z",
        "generateName": "hello-world-",
        "generation": 5,
        "labels": {
            "workflows.argoproj.io/controller-instanceid": "my-instanceid",
            "workflows.argoproj.io/completed": "true",
            "workflows.argoproj.io/phase": "Succeeded"
        },
        "name": "hello-world-b6h5m-test",
        "namespace": "test",
        "resourceVersion": "52919656",
        "selfLink": "/apis/argoproj.io/v1alpha1/namespaces/workflows/workflows/hello-world-b6h5m",
        "uid": "91066a6c-1ddc-11ea-b443-42010aa80075"
    },
    "spec": {

        "entrypoint": "whalesay",
        "templates": [
            {

                "container": {
                    "args": [
                        "hello world"
                    ],
                    "command": [
                        "cowsay"
                    ],
                    "image": "docker/whalesay:latest",
                    "name": "",
                    "resources": {}
                },
                "inputs": {},
                "metadata": {},
                "name": "whalesay",
                "outputs": {}
            }
        ]
    },
    "status": {
        "finishedAt": "2019-12-13T19:12:59Z",
        "nodes": {
            "hello-world-b6h5m": {
                "displayName": "hello-world-b6h5m",
                "finishedAt": "2019-12-13T19:12:58Z",
                "id": "hello-world-b6h5m",
                "name": "hello-world-b6h5m",
                "phase": "Succeeded",
                "startedAt": "2019-12-13T19:12:55Z",
                "templateName": "whalesay",
                "type": "Pod"
            }
        },
        "phase": "Succeeded",
        "startedAt": "2019-12-13T19:12:55Z"
    }
}
`

const wf5 = `
{
    "apiVersion": "argoproj.io/v1alpha1",
    "kind": "Workflow",
    "metadata": {
        "creationTimestamp": "2019-12-13T23:36:32Z",
        "generateName": "hello-world-",
        "generation": 5,
        "labels": {
            "workflows.argoproj.io/controller-instanceid": "my-instanceid",
            "workflows.argoproj.io/completed": "false",
            "workflows.argoproj.io/phase": "Running"
        },
        "name": "hello-world-9tql2-run",
        "namespace": "workflows",
        "resourceVersion": "53020772",
        "selfLink": "/apis/argoproj.io/v1alpha1/namespaces/workflows/workflows/hello-world-9tql2",
        "uid": "6522aff1-1e01-11ea-b443-42010aa80073"
    },
    "spec": {

        "entrypoint": "whalesay",
        "templates": [
            {

                "container": {
                    "args": [
                        "hello world"
                    ],
                    "command": [
                        "cowsay"
                    ],
                    "image": "docker/whalesay:latest",
                    "name": "",
                    "resources": {}
                },
                "inputs": {},
                "metadata": {},
                "name": "whalesay",
                "outputs": {}
            }
        ]
    },
    "status": {
        "finishedAt": "2019-12-13T23:36:40Z",
        "nodes": {
            "hello-world-9tql2": {
                "displayName": "hello-world-9tql2-run",
                "finishedAt": "2019-12-13T23:36:39Z",
                "id": "hello-world-9tql2",
                "name": "hello-world-9tql2",
                "phase": "Running",
                "startedAt": "2019-12-13T23:36:32Z",
                "templateName": "whalesay",
                "type": "Pod"
            }
        },
        "phase": "Running",
        "startedAt": "2019-12-13T23:36:32Z"
    }
}
`

const failedWf = `
{
    "apiVersion": "argoproj.io/v1alpha1",
    "kind": "Workflow",
    "metadata": {
        "name": "failed",
        "namespace": "workflows",
        "labels": {
            "workflows.argoproj.io/controller-instanceid": "my-instanceid"
        }
    },
    "spec": {
        "entrypoint": "whalesay",
        "templates": [
            {
                "container": {
                    "image": "docker/whalesay:latest"
                },
                "name": "whalesay"
            }
        ]
    },
    "status": {
        "phase": "Failed"
    }
}
`

const workflow1 = `
{
  "namespace": "default",
  "workflow": {
    "apiVersion": "argoproj.io/v1alpha1",
    "kind": "Workflow",
    "metadata": {
	  "generateName": "hello-world-"
    },
    "spec": {
      "entrypoint": "whalesay",
      "templates": [
        {
          "name": "whalesay",
          "container": {
            "image": "docker/whalesay:latest",
            "command": [
              "cowsay"
            ],
            "args": [
              "hello world"
            ]
          }
        }
      ]
    }
  }
}
`

const workflowtmpl = `
{
  "apiVersion": "argoproj.io/v1alpha1",
  "kind": "WorkflowTemplate",
  "metadata": {
    "name": "workflow-template-whalesay-template",
    "namespace": "workflows",
    "labels": {
      "workflows.argoproj.io/controller-instanceid": "my-instanceid"
    }
  },
  "spec": {
	"workflowMetadata": {
	 "Labels": {
		"labelTest": "test"
	 },
	 "annotations": {
		"annotationTest": "test"
	 }
	},
    "entrypoint": "whalesay-template",
    "arguments": {
      "parameters": [
        {
          "name": "message"
        }
      ]
    },
    "templates": [
      {
        "name": "whalesay-template",
        "inputs": {
          "parameters": [
            {
              "name": "message"
            }
          ]
        },
        "container": {
          "image": "docker/whalesay",
          "command": [
            "cowsay"
          ],
          "args": [
            "{{inputs.parameters.message}}"
          ]
        }
      }
    ]
  }
}
`

const cronwf = `
{
  "apiVersion": "argoproj.io/v1alpha1",
  "kind": "CronWorkflow",
  "metadata": {
    "name": "hello-world",
	"namespace": "workflows",
    "labels": {
      "workflows.argoproj.io/controller-instanceid": "my-instanceid"
    }
  },
  "spec": {
    "schedules": ["* * * * *"],
    "timezone": "America/Los_Angeles",
    "startingDeadlineSeconds": 0,
    "concurrencyPolicy": "Replace",
    "successfulJobsHistoryLimit": 4,
    "failedJobsHistoryLimit": 4,
    "suspend": false,
    "workflowSpec": {
      "entrypoint": "whalesay",
      "templates": [
        {
          "name": "whalesay",
          "container": {
            "image": "docker/whalesay:latest",
            "command": [
              "cowsay"
            ],
            "args": [
              "🕓 hello world"
            ]
          }
        }
      ]
    }
  }
}
`

const clusterworkflowtmpl = `
{
  "apiVersion": "argoproj.io/v1alpha1",
  "kind": "ClusterWorkflowTemplate",
  "metadata": {
    "name": "cluster-workflow-template-whalesay-template",
    "labels": {
      "workflows.argoproj.io/controller-instanceid": "my-instanceid"
    }
  },
  "spec": {
	"workflowMetadata": {
	 "Labels": {
		"labelTest": "test"
	 },
	 "annotations": {
		"annotationTest": "test"
	 }
	},
    "entrypoint": "whalesay-template",
    "arguments": {
      "parameters": [
        {
          "name": "message",
          "value": "hello world"
        }
      ]
    },
    "templates": [
      {
        "name": "whalesay-template",
        "inputs": {
          "parameters": [
            {
              "name": "message"
            }
          ]
        },
        "container": {
          "image": "docker/whalesay",
          "command": [
            "cowsay"
          ],
          "args": [
            "{{inputs.parameters.message}}"
          ]
        }
      }
    ]
  }
}
`

const userEmailLabel = "my-sub.at.your.org"

func getWorkflowServer(t *testing.T) (workflowpkg.WorkflowServiceServer, context.Context) {
	t.Helper()
	var unlabelledObj, wfObj1, wfObj2, wfObj3, wfObj4, wfObj5, failedWfObj v1alpha1.Workflow
	var wftmpl v1alpha1.WorkflowTemplate
	var cwfTmpl v1alpha1.ClusterWorkflowTemplate
	var cronwfObj v1alpha1.CronWorkflow

	v1alpha1.MustUnmarshal(unlabelled, &unlabelledObj)
	v1alpha1.MustUnmarshal(wf1, &wfObj1)
	v1alpha1.MustUnmarshal(wf2, &wfObj2)
	v1alpha1.MustUnmarshal(wf3, &wfObj3)
	v1alpha1.MustUnmarshal(wf4, &wfObj4)
	v1alpha1.MustUnmarshal(wf5, &wfObj5)
	v1alpha1.MustUnmarshal(failedWf, &failedWfObj)
	v1alpha1.MustUnmarshal(workflowtmpl, &wftmpl)
	v1alpha1.MustUnmarshal(cronwf, &cronwfObj)
	v1alpha1.MustUnmarshal(clusterworkflowtmpl, &cwfTmpl)

	offloadNodeStatusRepo := &mocks.OffloadNodeStatusRepo{}
	offloadNodeStatusRepo.On("IsEnabled", mock.Anything).Return(true)
	offloadNodeStatusRepo.On("List", mock.Anything).Return(map[sqldb.UUIDVersion]v1alpha1.Nodes{}, nil)

	archivedRepo := &mocks.WorkflowArchive{}

	archivedRepo.On("GetWorkflow", mock.Anything, "", "test", "hello-world-9tql2-test").Return(&v1alpha1.Workflow{
		ObjectMeta: metav1.ObjectMeta{Name: "hello-world-9tql2-test", Namespace: "test"},
		Spec: v1alpha1.WorkflowSpec{
			Entrypoint: "my-entrypoint",
			Templates: []v1alpha1.Template{
				{Name: "my-entrypoint", Container: &corev1.Container{}},
			},
		},
	}, nil)
	archivedRepo.On("GetWorkflow", mock.Anything, "", "test", "not-found").Return(nil, nil)
	archivedRepo.On("GetWorkflow", mock.Anything, "", "test", "unlabelled").Return(nil, nil)
	archivedRepo.On("GetWorkflow", mock.Anything, "", "workflows", "latest").Return(nil, nil)
	archivedRepo.On("GetWorkflow", mock.Anything, "", "workflows", "hello-world-9tql2-not").Return(nil, nil)
	// Mock for UID-based lookups on archive
	archivedRepo.On("GetWorkflow", mock.Anything, "91066a6c-1ddc-11ea-b443-42010aa80099", "test", "hello-world-9tql2-test").Return(&v1alpha1.Workflow{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "hello-world-9tql2-test",
			Namespace: "test",
			UID:       "91066a6c-1ddc-11ea-b443-42010aa80099",
			Labels: map[string]string{
				common.LabelKeyControllerInstanceID: "my-instanceid", // necessary to pass validation
			},
		},
	}, nil)
	r, err := labels.ParseToRequirements("workflows.argoproj.io/controller-instanceid=my-instanceid")
	if err != nil {
		panic(err)
	}
	archivedRepo.On("CountWorkflows", mock.Anything, sutils.ListOptions{Namespace: "workflows", LabelRequirements: r}).Return(int64(2), nil)
	archivedRepo.On("ListWorkflows", mock.Anything, sutils.ListOptions{Namespace: "workflows", Limit: -2, LabelRequirements: r}).Return(v1alpha1.Workflows{wfObj2, failedWfObj}, nil)
	archivedRepo.On("HasMoreWorkflows", mock.Anything, sutils.ListOptions{Namespace: "workflows", LabelRequirements: r}).Return(false, nil)
	archivedRepo.On("CountWorkflows", mock.Anything, sutils.ListOptions{Namespace: "test", LabelRequirements: r}).Return(int64(1), nil)
	archivedRepo.On("ListWorkflows", mock.Anything, sutils.ListOptions{Namespace: "test", Limit: -1, LabelRequirements: r}).Return(v1alpha1.Workflows{wfObj4}, nil)
	archivedRepo.On("HasMoreWorkflows", mock.Anything, sutils.ListOptions{Namespace: "test", LabelRequirements: r}).Return(false, nil)

	kubeClientSet := fake.NewClientset()
	kubeClientSet.PrependReactor("create", "selfsubjectaccessreviews", func(action ktesting.Action) (handled bool, ret runtime.Object, err error) {
		return true, &authorizationv1.SelfSubjectAccessReview{
			Status: authorizationv1.SubjectAccessReviewStatus{Allowed: true},
		}, nil
	})
	wfClientset := v1alpha.NewClientset(&unlabelledObj, &wfObj1, &wfObj2, &wfObj3, &wfObj4, &wfObj5, &failedWfObj, &wftmpl, &cronwfObj, &cwfTmpl)
	wfClientset.PrependReactor("create", "workflows", generateNameReactor)
	ctx := logging.TestContext(t.Context())
	ctx = context.WithValue(context.WithValue(context.WithValue(ctx, auth.WfKey, wfClientset), auth.KubeKey, kubeClientSet), auth.ClaimsKey, &types.Claims{Claims: jwt.Claims{Subject: "my-sub"}, Email: "my-sub@your.org"})
	listOptions := &metav1.ListOptions{}
	instanceIDSvc := instanceid.NewService("my-instanceid")
	instanceIDSvc.With(listOptions)
	wfStore, err := store.NewSQLiteStore(instanceIDSvc)
	if err != nil {
		panic(err)
	}
	if err = wfStore.Add(&wfObj1); err != nil {
		panic(err)
	}
	if err = wfStore.Add(&wfObj3); err != nil {
		panic(err)
	}
	if err = wfStore.Add(&wfObj5); err != nil {
		panic(err)
	}
	namespaceAll := metav1.NamespaceAll
	wftmplStore := workflowtemplate.NewClientStore()
	cwftmplStore := clusterworkflowtemplate.NewClientStore()
	server := NewServer(ctx, instanceIDSvc, offloadNodeStatusRepo, archivedRepo, wfClientset, wfStore, wfStore, wftmplStore, cwftmplStore, nil, &namespaceAll, nil)
	return server, ctx
}

// generateNameReactor implements the logic required for the GenerateName field to work when using
// the fake client. Add it with client.PrependReactor to your fake client.
func generateNameReactor(action ktesting.Action) (handled bool, ret runtime.Object, err error) {
	wf := action.(ktesting.CreateAction).GetObject().(*v1alpha1.Workflow)
	if wf.Name == "" && wf.GenerateName != "" {
		wf.Name = fmt.Sprintf("%s%s", wf.GenerateName, rand.String(5))
	}
	return false, nil, nil
}

func getWorkflow(ctx context.Context, server workflowpkg.WorkflowServiceServer, namespace string, wfName string) (*v1alpha1.Workflow, error) {
	return server.GetWorkflow(ctx, &workflowpkg.WorkflowGetRequest{Name: wfName, Namespace: namespace})
}

func getWorkflowList(ctx context.Context, server workflowpkg.WorkflowServiceServer, namespace string) (*v1alpha1.WorkflowList, error) {
	return server.ListWorkflows(ctx, &workflowpkg.WorkflowListRequest{Namespace: namespace})
}

func TestCreateWorkflow(t *testing.T) {
	server, ctx := getWorkflowServer(t)
	var req workflowpkg.WorkflowCreateRequest
	v1alpha1.MustUnmarshal(workflow1, &req)
	wf, err := server.CreateWorkflow(ctx, &req)
	require.NoError(t, err)
	assert.NotNil(t, wf)
	assert.Contains(t, wf.Labels, common.LabelKeyControllerInstanceID)
	assert.Contains(t, wf.Labels, common.LabelKeyCreator)
	assert.Equal(t, userEmailLabel, wf.Labels[common.LabelKeyCreatorEmail])
}

type testWatchWorkflowServer struct {
	testServerStream
}

func (t testWatchWorkflowServer) Send(*workflowpkg.WorkflowWatchEvent) error {
	panic("implement me")
}

func TestWatchWorkflows(t *testing.T) {
	server, ctx := getWorkflowServer(t)
	wf := &v1alpha1.Workflow{
		Status: v1alpha1.WorkflowStatus{Phase: v1alpha1.WorkflowSucceeded},
	}
	v1alpha1.MustUnmarshal([]byte(wf1), &wf)
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		err := server.WatchWorkflows(&workflowpkg.WatchWorkflowsRequest{}, &testWatchWorkflowServer{testServerStream{ctx}})
		assert.NoError(t, err)
	}()
	cancel()
}

func TestWatchLatestWorkflow(t *testing.T) {
	server, ctx := getWorkflowServer(t)
	wf := &v1alpha1.Workflow{
		Status: v1alpha1.WorkflowStatus{Phase: v1alpha1.WorkflowSucceeded},
	}
	v1alpha1.MustUnmarshal([]byte(wf1), &wf)
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		err := server.WatchWorkflows(&workflowpkg.WatchWorkflowsRequest{
			ListOptions: &metav1.ListOptions{
				FieldSelector: util.GenerateFieldSelectorFromWorkflowName("@latest"),
			},
		}, &testWatchWorkflowServer{testServerStream{ctx}})
		assert.NoError(t, err)
	}()
	cancel()
}

func TestGetWorkflowWithNotFound(t *testing.T) {
	server, ctx := getWorkflowServer(t)
	t.Run("Labelled", func(t *testing.T) {
		wf, err := getWorkflow(ctx, server, "test", "not-found")
		require.Error(t, err)
		assert.Nil(t, wf)
	})
	t.Run("Unlabelled", func(t *testing.T) {
		_, err := getWorkflow(ctx, server, "test", "unlabelled")
		require.Error(t, err)
	})
}

func TestGetLatestWorkflow(t *testing.T) {
	_, ctx := getWorkflowServer(t)
	wfClient := ctx.Value(auth.WfKey).(versioned.Interface)
	wf, err := getLatestWorkflow(ctx, wfClient, "test")
	require.NoError(t, err)
	assert.Equal(t, "hello-world-9tql2-test", wf.Name)
}

func TestGetWorkflow(t *testing.T) {
	server, ctx := getWorkflowServer(t)
	s := server.(*workflowServer)
	wfClient := auth.GetWfClient(ctx)
	wf, err := s.getWorkflow(ctx, wfClient, "test", "hello-world-9tql2-test", "", metav1.GetOptions{})
	require.NoError(t, err)
	assert.NotNil(t, wf)
	wf, err = s.getWorkflow(ctx, wfClient, "test", "hello-world-9tql2-test", "", metav1.GetOptions{})
	require.NoError(t, err)
	assert.NotNil(t, wf)
}

func TestValidateWorkflow(t *testing.T) {
	server, ctx := getWorkflowServer(t)
	s := server.(*workflowServer)
	wfClient := auth.GetWfClient(ctx)
	wf, err := s.getWorkflow(ctx, wfClient, "test", "hello-world-9tql2-test", "", metav1.GetOptions{})
	require.NoError(t, err)
	require.NoError(t, s.validateWorkflow(wf))
}

func TestGetWorkflowByUID(t *testing.T) {
	server, ctx := getWorkflowServer(t)
	s := server.(*workflowServer)
	wfClient := auth.GetWfClient(ctx)

	t.Run("GetWorkflowWithValidUID", func(t *testing.T) {
		wf, err := s.getWorkflow(ctx, wfClient, "test", "hello-world-9tql2-test", "6522aff1-1e01-11ea-b443-42010aa80074", metav1.GetOptions{})
		require.NoError(t, err)
		assert.NotNil(t, wf)
		assert.Equal(t, "hello-world-9tql2-test", wf.Name)
		assert.Equal(t, "6522aff1-1e01-11ea-b443-42010aa80074", string(wf.UID))
	})

	t.Run("GetWorkflowWithUIDMatchesClusterUID", func(t *testing.T) {
		wfWithUID, err := s.getWorkflow(ctx, wfClient, "test", "hello-world-9tql2-test", "6522aff1-1e01-11ea-b443-42010aa80074", metav1.GetOptions{})
		require.NoError(t, err)
		assert.NotNil(t, wfWithUID)
		wfWithoutUID, err := s.getWorkflow(ctx, wfClient, "test", "hello-world-9tql2-test", "", metav1.GetOptions{})
		require.NoError(t, err)
		assert.NotNil(t, wfWithoutUID)
		assert.Equal(t, wfWithoutUID, wfWithUID)
	})

	t.Run("GetWorkflowWithMismatchedUID", func(t *testing.T) {
		// The cluster has uid "6522aff1-1e01-11ea-b443-42010aa80074"
		// archive has uid "91066a6c-1ddc-11ea-b443-42010aa80099"
		wf, err := s.getWorkflow(ctx, wfClient, "test", "hello-world-9tql2-test", "91066a6c-1ddc-11ea-b443-42010aa80099", metav1.GetOptions{})
		require.NoError(t, err)
		assert.NotNil(t, wf)
		assert.Equal(t, "91066a6c-1ddc-11ea-b443-42010aa80099", string(wf.UID))
	})

	t.Run("GetClusterWorkflowViaAPI", func(t *testing.T) {
		// Test the full API with UID parameter
		wf, err := server.GetWorkflow(ctx, &workflowpkg.WorkflowGetRequest{
			Name:      "hello-world-9tql2-test",
			Namespace: "test",
			Uid:       "6522aff1-1e01-11ea-b443-42010aa80074",
		})
		require.NoError(t, err)
		assert.NotNil(t, wf)
		assert.Equal(t, "hello-world-9tql2-test", wf.Name)
		assert.Equal(t, "6522aff1-1e01-11ea-b443-42010aa80074", string(wf.UID))
	})

	t.Run("GetClusterWorkflowViaAPIWithoutUID", func(t *testing.T) {
		// Test the full API without UID parameter
		wf, err := server.GetWorkflow(ctx, &workflowpkg.WorkflowGetRequest{
			Name:      "hello-world-9tql2-test",
			Namespace: "test",
			Uid:       "",
		})
		require.NoError(t, err)
		assert.NotNil(t, wf)
		assert.Equal(t, "hello-world-9tql2-test", wf.Name)
		assert.Equal(t, "6522aff1-1e01-11ea-b443-42010aa80074", string(wf.UID))
	})

	t.Run("GetArchivedWorkflowViaAPI", func(t *testing.T) {
		wf, err := server.GetWorkflow(ctx, &workflowpkg.WorkflowGetRequest{
			Name:      "hello-world-9tql2-test",
			Namespace: "test",
			Uid:       "91066a6c-1ddc-11ea-b443-42010aa80099",
		})
		require.NoError(t, err)
		assert.NotNil(t, wf)
		assert.Equal(t, "91066a6c-1ddc-11ea-b443-42010aa80099", string(wf.UID))
	})
}

func TestListWorkflow(t *testing.T) {
	server, ctx := getWorkflowServer(t)
	wfl, err := getWorkflowList(ctx, server, "workflows")
	require.NoError(t, err)
	assert.NotNil(t, wfl)
	assert.Len(t, wfl.Items, 4)
	wfl, err = getWorkflowList(ctx, server, "test")
	require.NoError(t, err)
	assert.NotNil(t, wfl)
	assert.Len(t, wfl.Items, 2)
}

func TestDeleteWorkflow(t *testing.T) {
	server, ctx := getWorkflowServer(t)
	t.Run("Labelled", func(t *testing.T) {
		delRsp, err := server.DeleteWorkflow(ctx, &workflowpkg.WorkflowDeleteRequest{Name: "hello-world-b6h5m", Namespace: "workflows"})
		require.NoError(t, err)
		assert.NotNil(t, delRsp)
	})
	t.Run("Unlabelled", func(t *testing.T) {
		_, err := server.DeleteWorkflow(ctx, &workflowpkg.WorkflowDeleteRequest{Name: "unlabelled", Namespace: "workflows"})
		require.Error(t, err)
	})
	t.Run("Latest", func(t *testing.T) {
		_, err := server.DeleteWorkflow(ctx, &workflowpkg.WorkflowDeleteRequest{Name: "@latest", Namespace: "workflows"})
		require.NoError(t, err)
	})
}

func TestRetryWorkflow(t *testing.T) {
	server, ctx := getWorkflowServer(t)
	t.Run("Labelled", func(t *testing.T) {
		retried, err := server.RetryWorkflow(ctx, &workflowpkg.WorkflowRetryRequest{Name: "failed", Namespace: "workflows"})
		require.NoError(t, err)
		assert.NotNil(t, retried)
		assert.Equal(t, string(creator.ActionRetry), retried.Labels[common.LabelKeyAction])
	})
	t.Run("Unlabelled", func(t *testing.T) {
		_, err := server.RetryWorkflow(ctx, &workflowpkg.WorkflowRetryRequest{Name: "unlabelled", Namespace: "workflows"})
		require.Error(t, err)
	})
	t.Run("Latest", func(t *testing.T) {
		_, err := server.RetryWorkflow(ctx, &workflowpkg.WorkflowRetryRequest{Name: "latest", Namespace: "workflows"})
		require.Error(t, err)
	})
}

func TestSuspendResumeWorkflow(t *testing.T) {
	server, ctx := getWorkflowServer(t)
	wf, err := server.SuspendWorkflow(ctx, &workflowpkg.WorkflowSuspendRequest{Name: "hello-world-9tql2-run", Namespace: "workflows"})
	require.NoError(t, err)
	assert.NotNil(t, wf)
	assert.True(t, *wf.Spec.Suspend)
	assert.Contains(t, wf.Labels, common.LabelKeyActor)
	assert.Equal(t, string(creator.ActionSuspend), wf.Labels[common.LabelKeyAction])
	assert.Equal(t, userEmailLabel, wf.Labels[common.LabelKeyActorEmail])
	wf, err = server.ResumeWorkflow(ctx, &workflowpkg.WorkflowResumeRequest{Name: wf.Name, Namespace: wf.Namespace})
	require.NoError(t, err)
	assert.NotNil(t, wf)
	assert.Contains(t, wf.Labels, common.LabelKeyActor)
	assert.Equal(t, string(creator.ActionResume), wf.Labels[common.LabelKeyAction])
	assert.Equal(t, userEmailLabel, wf.Labels[common.LabelKeyActorEmail])
	assert.Nil(t, wf.Spec.Suspend)
}

func TestSuspendResumeWorkflowWithNotFound(t *testing.T) {
	server, ctx := getWorkflowServer(t)

	susWfReq := workflowpkg.WorkflowSuspendRequest{
		Name:      "hello-world-9tql2-not",
		Namespace: "workflows",
	}
	wf, err := server.SuspendWorkflow(ctx, &susWfReq)
	assert.Nil(t, wf)
	require.Error(t, err)
	rsmWfReq := workflowpkg.WorkflowResumeRequest{
		Name:      "hello-world-9tql2-not",
		Namespace: "workflows",
	}
	wf, err = server.ResumeWorkflow(ctx, &rsmWfReq)
	assert.Nil(t, wf)
	require.Error(t, err)
}

func TestTerminateWorkflow(t *testing.T) {
	server, ctx := getWorkflowServer(t)

	wf, err := getWorkflow(ctx, server, "workflows", "hello-world-9tql2-run")
	require.NoError(t, err)
	rsmWfReq := workflowpkg.WorkflowTerminateRequest{
		Name:      wf.Name,
		Namespace: wf.Namespace,
	}
	wf, err = server.TerminateWorkflow(ctx, &rsmWfReq)
	assert.NotNil(t, wf)
	assert.Equal(t, v1alpha1.ShutdownStrategyTerminate, wf.Spec.Shutdown)
	assert.Contains(t, wf.Labels, common.LabelKeyActor)
	assert.Equal(t, string(creator.ActionTerminate), wf.Labels[common.LabelKeyAction])
	assert.Equal(t, userEmailLabel, wf.Labels[common.LabelKeyActorEmail])
	require.NoError(t, err)

	rsmWfReq = workflowpkg.WorkflowTerminateRequest{
		Name:      "hello-world-9tql2-not",
		Namespace: "workflows",
	}
	wf, err = server.TerminateWorkflow(ctx, &rsmWfReq)
	assert.Nil(t, wf)
	require.Error(t, err)
}

func TestStopWorkflow(t *testing.T) {
	server, ctx := getWorkflowServer(t)
	wf, err := getWorkflow(ctx, server, "workflows", "hello-world-9tql2-run")
	require.NoError(t, err)
	rsmWfReq := workflowpkg.WorkflowStopRequest{Name: wf.Name, Namespace: wf.Namespace}
	wf, err = server.StopWorkflow(ctx, &rsmWfReq)
	require.NoError(t, err)
	assert.NotNil(t, wf)
	assert.Equal(t, v1alpha1.WorkflowRunning, wf.Status.Phase)
	assert.Contains(t, wf.Labels, common.LabelKeyActor)
	assert.Equal(t, string(creator.ActionStop), wf.Labels[common.LabelKeyAction])
	assert.Equal(t, userEmailLabel, wf.Labels[common.LabelKeyActorEmail])
}

func TestResubmitWorkflow(t *testing.T) {
	server, ctx := getWorkflowServer(t)
	t.Run("Labelled", func(t *testing.T) {
		wf, err := server.ResubmitWorkflow(ctx, &workflowpkg.WorkflowResubmitRequest{Name: "hello-world-9tql2", Namespace: "workflows"})
		require.NoError(t, err)
		assert.NotNil(t, wf)
		assert.Contains(t, wf.Labels, common.LabelKeyCreator)
		assert.Equal(t, userEmailLabel, wf.Labels[common.LabelKeyCreatorEmail])
	})
	t.Run("Unlabelled", func(t *testing.T) {
		_, err := server.ResubmitWorkflow(ctx, &workflowpkg.WorkflowResubmitRequest{Name: "unlabelled", Namespace: "workflows"})
		require.Error(t, err)
	})
	t.Run("Latest", func(t *testing.T) {
		wf, err := server.ResubmitWorkflow(ctx, &workflowpkg.WorkflowResubmitRequest{Name: "@latest", Namespace: "workflows"})
		require.NoError(t, err)
		assert.NotNil(t, wf)
	})
}

func TestLintWorkflow(t *testing.T) {
	server, ctx := getWorkflowServer(t)
	wf := &v1alpha1.Workflow{}
	v1alpha1.MustUnmarshal(unlabelled, &wf)
	linted, err := server.LintWorkflow(ctx, &workflowpkg.WorkflowLintRequest{Workflow: wf})
	require.NoError(t, err)
	assert.NotNil(t, linted)
	assert.Contains(t, linted.Labels, common.LabelKeyControllerInstanceID)
	assert.Contains(t, linted.Labels, common.LabelKeyCreator)
}

type testPodLogsServer struct {
	testServerStream
}

func (t testPodLogsServer) Send(*workflowpkg.LogEntry) error {
	panic("implement me")
}

func TestPodLogs(t *testing.T) {
	server, ctx := getWorkflowServer(t)
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		err := server.PodLogs(&workflowpkg.WorkflowLogRequest{
			Name:       "hello-world-9tql2",
			Namespace:  "workflows",
			LogOptions: &corev1.PodLogOptions{},
		}, &testPodLogsServer{testServerStream{ctx}})
		assert.NoError(t, err)
	}()
	cancel()
}

func TestSubmitWorkflowFromResource(t *testing.T) {
	server, ctx := getWorkflowServer(t)
	t.Run("SubmitFromWorkflowTemplate fails if missing parameters", func(t *testing.T) {
		_, err := server.SubmitWorkflow(ctx, &workflowpkg.WorkflowSubmitRequest{
			Namespace:    "workflows",
			ResourceKind: "workflowtemplate",
			ResourceName: "workflow-template-whalesay-template",
		})
		require.EqualError(t, err, "rpc error: code = InvalidArgument desc = spec.arguments.message.value or spec.arguments.message.valueFrom is required")
	})
	t.Run("SubmitFromWorkflowTemplate", func(t *testing.T) {
		opts := v1alpha1.SubmitOpts{
			Parameters: []string{
				"message=hello",
			},
		}
		wf, err := server.SubmitWorkflow(ctx, &workflowpkg.WorkflowSubmitRequest{
			Namespace:     "workflows",
			ResourceKind:  "workflowtemplate",
			ResourceName:  "workflow-template-whalesay-template",
			SubmitOptions: &opts,
		})
		require.NoError(t, err)
		assert.NotNil(t, wf)
		assert.Contains(t, wf.Labels, common.LabelKeyControllerInstanceID)
		assert.Contains(t, wf.Labels, common.LabelKeyCreator)
		assert.Equal(t, userEmailLabel, wf.Labels[common.LabelKeyCreatorEmail])
	})
	t.Run("SubmitFromCronWorkflow", func(t *testing.T) {
		wf, err := server.SubmitWorkflow(ctx, &workflowpkg.WorkflowSubmitRequest{
			Namespace:    "workflows",
			ResourceKind: "cronworkflow",
			ResourceName: "hello-world",
		})
		require.NoError(t, err)
		assert.NotNil(t, wf)
		assert.Contains(t, wf.Labels, common.LabelKeyControllerInstanceID)
		assert.Contains(t, wf.Labels, common.LabelKeyCreator)
		assert.Equal(t, userEmailLabel, wf.Labels[common.LabelKeyCreatorEmail])
	})
	t.Run("SubmitFromClusterWorkflowTemplate", func(t *testing.T) {
		wf, err := server.SubmitWorkflow(ctx, &workflowpkg.WorkflowSubmitRequest{
			Namespace:    "workflows",
			ResourceKind: "ClusterWorkflowTemplate",
			ResourceName: "cluster-workflow-template-whalesay-template",
		})
		require.NoError(t, err)
		assert.NotNil(t, wf)
		assert.Contains(t, wf.Labels, common.LabelKeyControllerInstanceID)
		assert.Contains(t, wf.Labels, common.LabelKeyCreator)
		assert.Equal(t, userEmailLabel, wf.Labels[common.LabelKeyCreatorEmail])
	})
	t.Run("InvalidSubmitOptionsAreInvalidArgument", func(t *testing.T) {
		cases := map[string]*v1alpha1.SubmitOpts{
			"labels":      {Labels: "missing-equals"},
			"annotations": {Annotations: "missing-equals"},
			"parameters":  {Parameters: []string{"message"}},
		}
		for name, opts := range cases {
			t.Run(name, func(t *testing.T) {
				_, err := server.SubmitWorkflow(ctx, &workflowpkg.WorkflowSubmitRequest{
					Namespace:     "workflows",
					ResourceKind:  "workflowtemplate",
					ResourceName:  "workflow-template-whalesay-template",
					SubmitOptions: opts,
				})
				require.Error(t, err)
				assert.Equal(t, codes.InvalidArgument, status.Code(err), "%v", err)
			})
		}
	})
}

func TestSubmitWorkflowRejectsResourcesFromAnotherInstance(t *testing.T) {
	otherLabels := map[string]string{common.LabelKeyControllerInstanceID: "other-instanceid"}
	cases := []struct {
		name     string
		template runtime.Object
		kind     string
		resource string
	}{
		{
			name:     "WorkflowTemplate from another instance",
			template: &v1alpha1.WorkflowTemplate{ObjectMeta: metav1.ObjectMeta{Namespace: "test-ns", Name: "tpl", Labels: otherLabels}},
			kind:     "WorkflowTemplate",
			resource: "tpl",
		},
		{
			name:     "WorkflowTemplate without instance label",
			template: &v1alpha1.WorkflowTemplate{ObjectMeta: metav1.ObjectMeta{Namespace: "test-ns", Name: "tpl"}},
			kind:     "WorkflowTemplate",
			resource: "tpl",
		},
		{
			name:     "ClusterWorkflowTemplate from another instance",
			template: &v1alpha1.ClusterWorkflowTemplate{ObjectMeta: metav1.ObjectMeta{Name: "tpl", Labels: otherLabels}},
			kind:     "ClusterWorkflowTemplate",
			resource: "tpl",
		},
		{
			name:     "CronWorkflow from another instance",
			template: &v1alpha1.CronWorkflow{ObjectMeta: metav1.ObjectMeta{Namespace: "test-ns", Name: "tpl", Labels: otherLabels}},
			kind:     "CronWorkflow",
			resource: "tpl",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server, ctx := getWorkflowServerWithArtifacts(t, tc.template, nil)
			_, err := server.SubmitWorkflow(ctx, &workflowpkg.WorkflowSubmitRequest{
				Namespace:    "test-ns",
				ResourceKind: tc.kind,
				ResourceName: tc.resource,
			})
			require.Error(t, err)
			assert.Equal(t, codes.NotFound, status.Code(err), "%v", err)
		})
	}
}

// TestSubmitWorkflowWithArtifactOverride tests artifact override functionality during workflow submission
func TestSubmitWorkflowWithArtifactOverride(t *testing.T) {
	// WorkflowTemplate with artifact in arguments (has full location)
	wftWithArtifact := &v1alpha1.WorkflowTemplate{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "test-ns",
			Name:      "wft-with-artifact",
			Labels:    map[string]string{common.LabelKeyControllerInstanceID: "my-instanceid"},
		},
		Spec: v1alpha1.WorkflowSpec{
			Entrypoint: "main",
			Arguments: v1alpha1.Arguments{
				Artifacts: []v1alpha1.Artifact{
					{
						Name: "input-artifact",
						ArtifactLocation: v1alpha1.ArtifactLocation{
							S3: &v1alpha1.S3Artifact{
								S3Bucket: v1alpha1.S3Bucket{
									Endpoint: "s3.amazonaws.com",
									Bucket:   "my-bucket",
								},
								Key: "original/key.zip",
							},
						},
					},
				},
			},
			Templates: []v1alpha1.Template{
				{
					Name: "main",
					Container: &corev1.Container{
						Image:   "alpine",
						Command: []string{"cat"},
						Args:    []string{"/tmp/input"},
					},
					Inputs: v1alpha1.Inputs{
						Artifacts: v1alpha1.Artifacts{
							{
								Name: "input-artifact",
								Path: "/tmp/input",
							},
						},
					},
				},
			},
		},
	}

	// WorkflowTemplate without location (relies on default repository)
	wftNoLocation := &v1alpha1.WorkflowTemplate{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "test-ns",
			Name:      "wft-no-location",
			Labels:    map[string]string{common.LabelKeyControllerInstanceID: "my-instanceid"},
		},
		Spec: v1alpha1.WorkflowSpec{
			Entrypoint: "main",
			Arguments: v1alpha1.Arguments{
				Artifacts: []v1alpha1.Artifact{
					{
						Name: "input-artifact",
						// No ArtifactLocation - relies on default repository
					},
				},
			},
			Templates: []v1alpha1.Template{
				{
					Name: "main",
					Container: &corev1.Container{
						Image:   "alpine",
						Command: []string{"cat"},
						Args:    []string{"/tmp/input"},
					},
					Inputs: v1alpha1.Inputs{
						Artifacts: v1alpha1.Artifacts{
							{
								Name: "input-artifact",
								Path: "/tmp/input",
							},
						},
					},
				},
			},
		},
	}

	t.Run("Override artifact key with full location in template", func(t *testing.T) {
		server, ctx := getWorkflowServerWithArtifacts(t, wftWithArtifact, nil)

		wf, err := server.SubmitWorkflow(ctx, &workflowpkg.WorkflowSubmitRequest{
			Namespace:    "test-ns",
			ResourceKind: "WorkflowTemplate",
			ResourceName: "wft-with-artifact",
			SubmitOptions: &v1alpha1.SubmitOpts{
				Artifacts: []string{"input-artifact=uploads/test-ns/12345678-1234-4234-8234-123456789012/uploaded-file.zip"},
			},
		})
		require.NoError(t, err)
		assert.NotNil(t, wf)

		// Verify artifact key was overridden
		require.Len(t, wf.Spec.Arguments.Artifacts, 1)
		key, err := wf.Spec.Arguments.Artifacts[0].GetKey()
		require.NoError(t, err)
		assert.Equal(t, "uploads/test-ns/12345678-1234-4234-8234-123456789012/uploaded-file.zip", key)

		// Verify original location settings are preserved
		assert.Equal(t, "s3.amazonaws.com", wf.Spec.Arguments.Artifacts[0].S3.Endpoint)
		assert.Equal(t, "my-bucket", wf.Spec.Arguments.Artifacts[0].S3.Bucket)
	})

	t.Run("Override artifact key with default repository resolution", func(t *testing.T) {
		artifactRepo := &v1alpha1.ArtifactRepository{
			S3: &v1alpha1.S3ArtifactRepository{
				S3Bucket: v1alpha1.S3Bucket{
					Endpoint: "default-endpoint",
					Bucket:   "default-bucket",
				},
			},
		}
		server, ctx := getWorkflowServerWithArtifacts(t, wftNoLocation, artifactRepo)

		wf, err := server.SubmitWorkflow(ctx, &workflowpkg.WorkflowSubmitRequest{
			Namespace:    "test-ns",
			ResourceKind: "WorkflowTemplate",
			ResourceName: "wft-no-location",
			SubmitOptions: &v1alpha1.SubmitOpts{
				Artifacts: []string{"input-artifact=uploads/test-ns/87654321-4321-4321-8321-210987654321/uploaded-file.zip"},
			},
		})
		require.NoError(t, err)
		assert.NotNil(t, wf)

		// Verify artifact key was overridden
		require.Len(t, wf.Spec.Arguments.Artifacts, 1)
		key, err := wf.Spec.Arguments.Artifacts[0].GetKey()
		require.NoError(t, err)
		assert.Equal(t, "uploads/test-ns/87654321-4321-4321-8321-210987654321/uploaded-file.zip", key)

		// Verify location was resolved from default repository
		assert.Equal(t, "default-endpoint", wf.Spec.Arguments.Artifacts[0].S3.Endpoint)
		assert.Equal(t, "default-bucket", wf.Spec.Arguments.Artifacts[0].S3.Bucket)
	})

	t.Run("Submit without artifact override", func(t *testing.T) {
		server, ctx := getWorkflowServerWithArtifacts(t, wftWithArtifact, nil)

		wf, err := server.SubmitWorkflow(ctx, &workflowpkg.WorkflowSubmitRequest{
			Namespace:    "test-ns",
			ResourceKind: "WorkflowTemplate",
			ResourceName: "wft-with-artifact",
		})
		require.NoError(t, err)
		assert.NotNil(t, wf)

		// Artifact override processing should not happen - artifacts will be empty
		// because workflowTemplateRef is used and no override was provided
		assert.Empty(t, wf.Spec.Arguments.Artifacts)
	})

	for name, key := range map[string]string{
		"traversal":               "uploads/test-ns/12345678-1234-4234-8234-123456789012/../../../etc/passwd",
		"wrong namespace":         "uploads/other-ns/12345678-1234-4234-8234-123456789012/file.zip",
		"bad uuid segment":        "uploads/test-ns/not-a-uuid/file.zip",
		"missing uploads/ prefix": "some/other/key/file.zip",
	} {
		t.Run("Reject override with "+name, func(t *testing.T) {
			server, ctx := getWorkflowServerWithArtifacts(t, wftWithArtifact, nil)

			_, err := server.SubmitWorkflow(ctx, &workflowpkg.WorkflowSubmitRequest{
				Namespace:    "test-ns",
				ResourceKind: "WorkflowTemplate",
				ResourceName: "wft-with-artifact",
				SubmitOptions: &v1alpha1.SubmitOpts{
					Artifacts: []string{"input-artifact=" + key},
				},
			})
			require.Error(t, err)
			assert.Equal(t, codes.InvalidArgument, status.Code(err))
		})
	}
}

// TestSubmitWorkflowWithArtifactOverride_ClusterScope tests that submitting a workflow
// from a ClusterWorkflowTemplate resolves the template artifacts via the cluster-scoped
// client (not the namespace-scoped one) and applies the override the same way.
func TestSubmitWorkflowWithArtifactOverride_ClusterScope(t *testing.T) {
	cwftWithArtifact := &v1alpha1.ClusterWorkflowTemplate{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "cwft-with-artifact",
			Labels: map[string]string{common.LabelKeyControllerInstanceID: "my-instanceid"},
		},
		Spec: v1alpha1.WorkflowSpec{
			Entrypoint: "main",
			Arguments: v1alpha1.Arguments{
				Artifacts: []v1alpha1.Artifact{
					{
						Name: "input-artifact",
						ArtifactLocation: v1alpha1.ArtifactLocation{
							S3: &v1alpha1.S3Artifact{
								S3Bucket: v1alpha1.S3Bucket{
									Endpoint: "s3.amazonaws.com",
									Bucket:   "my-bucket",
								},
								Key: "original/key.zip",
							},
						},
					},
				},
			},
			Templates: []v1alpha1.Template{
				{
					Name: "main",
					Container: &corev1.Container{
						Image:   "alpine",
						Command: []string{"cat"},
						Args:    []string{"/tmp/input"},
					},
					Inputs: v1alpha1.Inputs{
						Artifacts: v1alpha1.Artifacts{
							{Name: "input-artifact", Path: "/tmp/input"},
						},
					},
				},
			},
		},
	}

	server, ctx := getWorkflowServerWithArtifacts(t, cwftWithArtifact, nil)

	wf, err := server.SubmitWorkflow(ctx, &workflowpkg.WorkflowSubmitRequest{
		Namespace:    "test-ns",
		ResourceKind: "ClusterWorkflowTemplate",
		ResourceName: "cwft-with-artifact",
		SubmitOptions: &v1alpha1.SubmitOpts{
			Artifacts: []string{"input-artifact=uploads/test-ns/12345678-1234-4234-8234-123456789012/uploaded-file.zip"},
		},
	})
	require.NoError(t, err)
	require.NotNil(t, wf)

	// Cluster-scoped template artifact should be copied into the workflow with its key overridden
	// and its non-key S3 location fields (endpoint, bucket) preserved.
	require.Len(t, wf.Spec.Arguments.Artifacts, 1)
	key, err := wf.Spec.Arguments.Artifacts[0].GetKey()
	require.NoError(t, err)
	assert.Equal(t, "uploads/test-ns/12345678-1234-4234-8234-123456789012/uploaded-file.zip", key)
	assert.Equal(t, "s3.amazonaws.com", wf.Spec.Arguments.Artifacts[0].S3.Endpoint)
	assert.Equal(t, "my-bucket", wf.Spec.Arguments.Artifacts[0].S3.Bucket)
}

// TestSubmitWorkflowWithArtifactOverride_MalformedOverride tests that malformed
// SubmitOpts.Artifacts entries (missing `=`, empty name, empty key) are rejected
// with codes.InvalidArgument by the ParseArtifactOverrides fail-fast semantics.
func TestSubmitWorkflowWithArtifactOverride_MalformedOverride(t *testing.T) {
	wftWithArtifact := &v1alpha1.WorkflowTemplate{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "test-ns",
			Name:      "wft-with-artifact",
			Labels:    map[string]string{common.LabelKeyControllerInstanceID: "my-instanceid"},
		},
		Spec: v1alpha1.WorkflowSpec{
			Entrypoint: "main",
			Arguments: v1alpha1.Arguments{
				Artifacts: []v1alpha1.Artifact{
					{
						Name: "input-artifact",
						ArtifactLocation: v1alpha1.ArtifactLocation{
							S3: &v1alpha1.S3Artifact{
								S3Bucket: v1alpha1.S3Bucket{Endpoint: "s3.amazonaws.com", Bucket: "my-bucket"},
								Key:      "original/key.zip",
							},
						},
					},
				},
			},
			Templates: []v1alpha1.Template{
				{
					Name:      "main",
					Container: &corev1.Container{Image: "alpine", Command: []string{"cat"}, Args: []string{"/tmp/input"}},
					Inputs:    v1alpha1.Inputs{Artifacts: v1alpha1.Artifacts{{Name: "input-artifact", Path: "/tmp/input"}}},
				},
			},
		},
	}

	// Each entry is a single malformed value that should trip ParseArtifactOverrides fail-fast.
	for name, override := range map[string]string{
		"no equals sign": "input-artifact",
		"empty name":     "=uploads/test-ns/12345678-1234-4234-8234-123456789012/file.zip",
		"empty key":      "input-artifact=",
	} {
		t.Run(name, func(t *testing.T) {
			server, ctx := getWorkflowServerWithArtifacts(t, wftWithArtifact, nil)

			_, err := server.SubmitWorkflow(ctx, &workflowpkg.WorkflowSubmitRequest{
				Namespace:    "test-ns",
				ResourceKind: "WorkflowTemplate",
				ResourceName: "wft-with-artifact",
				SubmitOptions: &v1alpha1.SubmitOpts{
					Artifacts: []string{override},
				},
			})
			require.Error(t, err)
			assert.Equal(t, codes.InvalidArgument, status.Code(err))
		})
	}
}

// TestSubmitWorkflowWithArtifactOverride_OtherInstanceRejected tests that the artifact-override
// path does not copy artifact config from a WorkflowTemplate managed by a different Argo Server
// instance. The override branch Gets the template via the raw client, bypassing the
// instance-ID-filtered store, so it must enforce the instance-ID boundary itself and return
// NotFound for a template labeled with another instance ID.
func TestSubmitWorkflowWithArtifactOverride_OtherInstanceRejected(t *testing.T) {
	wftOtherInstance := &v1alpha1.WorkflowTemplate{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "test-ns",
			Name:      "wft-with-artifact",
			Labels:    map[string]string{common.LabelKeyControllerInstanceID: "other-instanceid"},
		},
		Spec: v1alpha1.WorkflowSpec{
			Entrypoint: "main",
			Arguments: v1alpha1.Arguments{
				Artifacts: []v1alpha1.Artifact{
					{
						Name: "input-artifact",
						ArtifactLocation: v1alpha1.ArtifactLocation{
							S3: &v1alpha1.S3Artifact{
								S3Bucket: v1alpha1.S3Bucket{Endpoint: "s3.amazonaws.com", Bucket: "other-bucket"},
								Key:      "original/key.zip",
							},
						},
					},
				},
			},
			Templates: []v1alpha1.Template{
				{
					Name:      "main",
					Container: &corev1.Container{Image: "alpine", Command: []string{"cat"}, Args: []string{"/tmp/input"}},
					Inputs:    v1alpha1.Inputs{Artifacts: v1alpha1.Artifacts{{Name: "input-artifact", Path: "/tmp/input"}}},
				},
			},
		},
	}

	server, ctx := getWorkflowServerWithArtifacts(t, wftOtherInstance, nil)

	_, err := server.SubmitWorkflow(ctx, &workflowpkg.WorkflowSubmitRequest{
		Namespace:    "test-ns",
		ResourceKind: "WorkflowTemplate",
		ResourceName: "wft-with-artifact",
		SubmitOptions: &v1alpha1.SubmitOpts{
			Artifacts: []string{"input-artifact=uploads/test-ns/12345678-1234-4234-8234-123456789012/uploaded-file.zip"},
		},
	})
	require.Error(t, err)
	assert.Equal(t, codes.NotFound, status.Code(err))
}

// TestSubmitWorkflowWithArtifactOverride_UnmatchedRejected tests that an override whose
// name matches no template artifact is rejected with InvalidArgument instead of being
// silently dropped (which would run the workflow with the template's default key after the
// UI reported the upload as successful).
func TestSubmitWorkflowWithArtifactOverride_UnmatchedRejected(t *testing.T) {
	wftWithArtifact := &v1alpha1.WorkflowTemplate{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "test-ns",
			Name:      "wft-with-artifact",
			Labels:    map[string]string{common.LabelKeyControllerInstanceID: "my-instanceid"},
		},
		Spec: v1alpha1.WorkflowSpec{
			Entrypoint: "main",
			Arguments: v1alpha1.Arguments{
				Artifacts: []v1alpha1.Artifact{
					{
						Name: "input-artifact",
						ArtifactLocation: v1alpha1.ArtifactLocation{
							S3: &v1alpha1.S3Artifact{
								S3Bucket: v1alpha1.S3Bucket{Endpoint: "s3.amazonaws.com", Bucket: "my-bucket"},
								Key:      "original/key.zip",
							},
						},
					},
				},
			},
			Templates: []v1alpha1.Template{
				{
					Name:      "main",
					Container: &corev1.Container{Image: "alpine", Command: []string{"cat"}, Args: []string{"/tmp/input"}},
					Inputs:    v1alpha1.Inputs{Artifacts: v1alpha1.Artifacts{{Name: "input-artifact", Path: "/tmp/input"}}},
				},
			},
		},
	}

	server, ctx := getWorkflowServerWithArtifacts(t, wftWithArtifact, nil)

	_, err := server.SubmitWorkflow(ctx, &workflowpkg.WorkflowSubmitRequest{
		Namespace:    "test-ns",
		ResourceKind: "WorkflowTemplate",
		ResourceName: "wft-with-artifact",
		SubmitOptions: &v1alpha1.SubmitOpts{
			Artifacts: []string{"wrong-name=uploads/test-ns/12345678-1234-4234-8234-123456789012/uploaded-file.zip"},
		},
	})
	require.Error(t, err)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
}

// getWorkflowServerWithArtifacts creates a workflow server with artifact support for testing.
// Pass either a *v1alpha1.WorkflowTemplate or *v1alpha1.ClusterWorkflowTemplate (or both)
// so the same helper can back namespaced- and cluster-scoped tests.
func getWorkflowServerWithArtifacts(t *testing.T, template runtime.Object, defaultRepo *v1alpha1.ArtifactRepository) (workflowpkg.WorkflowServiceServer, context.Context) {
	t.Helper()

	offloadNodeStatusRepo := &mocks.OffloadNodeStatusRepo{}
	offloadNodeStatusRepo.On("IsEnabled", mock.Anything).Return(true)
	offloadNodeStatusRepo.On("List", mock.Anything).Return(map[sqldb.UUIDVersion]v1alpha1.Nodes{}, nil)

	archivedRepo := &mocks.WorkflowArchive{}

	kubeClientSet := fake.NewSimpleClientset()
	kubeClientSet.PrependReactor("create", "selfsubjectaccessreviews", func(action ktesting.Action) (handled bool, ret runtime.Object, err error) {
		return true, &authorizationv1.SelfSubjectAccessReview{
			Status: authorizationv1.SubjectAccessReviewStatus{Allowed: true},
		}, nil
	})

	wfClientset := v1alpha.NewClientset(template)
	wfClientset.PrependReactor("create", "workflows", generateNameReactor)

	ctx := logging.TestContext(t.Context())
	ctx = context.WithValue(ctx, auth.WfKey, wfClientset)
	ctx = context.WithValue(ctx, auth.KubeKey, kubeClientSet)
	ctx = context.WithValue(ctx, auth.ClaimsKey, &types.Claims{Claims: jwt.Claims{Subject: "my-sub"}})

	wfStore, err := store.NewSQLiteStore(instanceid.NewService("my-instanceid"))
	require.NoError(t, err)

	wftmplStore := workflowtemplate.NewClientStore()
	cwftmplStore := clusterworkflowtemplate.NewClientStore()

	var artifactRepos artifactrepositories.Interface
	if defaultRepo != nil {
		artifactRepos = armocks.DummyArtifactRepositories(defaultRepo)
	}

	namespaceAll := metav1.NamespaceAll
	server := NewServer(ctx, instanceid.NewService("my-instanceid"), offloadNodeStatusRepo, archivedRepo, wfClientset, wfStore, wfStore, wftmplStore, cwftmplStore, nil, &namespaceAll, artifactRepos)

	return server, ctx
}

type capturingWatchWorkflowServer struct {
	testServerStream
	sent chan *workflowpkg.WorkflowWatchEvent
}

func (c *capturingWatchWorkflowServer) Send(ev *workflowpkg.WorkflowWatchEvent) error {
	c.sent <- ev
	return nil
}

// scriptedWatch stands in for the watch Kubernetes would open for the caller.
type scriptedWatch struct {
	events chan watch.Event
	once   sync.Once
}

func newScriptedWatch() *scriptedWatch {
	return &scriptedWatch{events: make(chan watch.Event, 16)}
}

func (w *scriptedWatch) ResultChan() <-chan watch.Event { return w.events }

func (w *scriptedWatch) Stop() { w.once.Do(func() { close(w.events) }) }

// nativeWatches records the watches the server asks Kubernetes for with the caller's client.
type nativeWatches struct {
	mu       sync.Mutex
	requests []metav1.ListOptions
	watchers []*scriptedWatch
}

func (n *nativeWatches) record(opts metav1.ListOptions) *scriptedWatch {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.requests = append(n.requests, opts)
	n.watchers = append(n.watchers, newScriptedWatch())
	return n.watchers[len(n.watchers)-1]
}

func (n *nativeWatches) count() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.requests)
}

func (n *nativeWatches) request(i int) metav1.ListOptions {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.requests[i]
}

// syncedWorkflowServer returns a workflow server whose watch hub is synced at hubVersion with no
// workflows, and records every watch it asks Kubernetes for.
const hubVersion = "opaque-hub-1"

func syncedWorkflowServer(t *testing.T) (*workflowServer, context.Context, *nativeWatches) {
	t.Helper()
	server, ctx := getWorkflowServer(t)
	s := server.(*workflowServer)
	native := &nativeWatches{}
	wfClientset := ctx.Value(auth.WfKey).(versioned.Interface).(*v1alpha.Clientset)
	wfClientset.PrependWatchReactor("workflows", func(action ktesting.Action) (bool, watch.Interface, error) {
		r := action.(ktesting.WatchAction).GetWatchRestrictions()
		opts := metav1.ListOptions{ResourceVersion: r.ResourceVersion, LabelSelector: r.Labels.String(), FieldSelector: r.Fields.String()}
		return true, native.record(opts), nil
	})
	require.NoError(t, s.watchHub.Replace(nil, hubVersion))
	return s, ctx, native
}

func hubTestWorkflow(name, version string) *v1alpha1.Workflow {
	return &v1alpha1.Workflow{ObjectMeta: metav1.ObjectMeta{
		UID: k8stypes.UID("uid-" + name), Name: name, Namespace: "test", ResourceVersion: version,
		Labels: map[string]string{common.LabelKeyControllerInstanceID: "my-instanceid"},
	}}
}

// startWatch runs WatchWorkflows the way the gRPC server does and returns the channel its result
// arrives on.
func startWatch(ctx context.Context, s *workflowServer, req *workflowpkg.WatchWorkflowsRequest, sent chan *workflowpkg.WorkflowWatchEvent) <-chan error {
	done := make(chan error, 1)
	go func() { done <- s.WatchWorkflows(req, &capturingWatchWorkflowServer{testServerStream{ctx}, sent}) }()
	return done
}

func requireSubscribers(t *testing.T, s *workflowServer, n int) {
	t.Helper()
	require.Eventually(t, func() bool { return s.watchHub.subscriberCount() == n }, 5*time.Second, 10*time.Millisecond)
}

// TestWatchWorkflowsHubEmitsInitialAddedForRV0 covers a single-run watch from the present: the
// initial event is the hub's row, read under the same lock as the subscription, so a change made
// after the lookup but before the subscription is neither lost nor announced twice.
func TestWatchWorkflowsHubEmitsInitialAddedForRV0(t *testing.T) {
	s, ctx, native := syncedWorkflowServer(t)
	require.NoError(t, s.watchHub.Add(hubTestWorkflow("hello-world-9tql2-test", "opaque-2")))
	// The change lands between the server's lookup of the workflow and its subscription.
	changed := hubTestWorkflow("hello-world-9tql2-test", "opaque-3")
	changed.Status.Phase = v1alpha1.WorkflowSucceeded
	require.NoError(t, s.watchHub.Update(changed))

	sent := make(chan *workflowpkg.WorkflowWatchEvent, 16)
	startWatch(ctx, s, &workflowpkg.WatchWorkflowsRequest{
		Namespace: "test",
		ListOptions: &metav1.ListOptions{
			FieldSelector:   util.GenerateFieldSelectorFromWorkflowName("hello-world-9tql2-test"),
			ResourceVersion: "0",
		},
	}, sent)
	requireSubscribers(t, s, 1)
	assert.Equal(t, 0, native.count(), "the hub serves a snapshot without a Kubernetes watch")

	ev := <-sent
	assert.Equal(t, string(watch.Added), ev.Type)
	assert.Equal(t, v1alpha1.WorkflowSucceeded, ev.Object.Status.Phase)

	require.NoError(t, s.watchHub.Delete(changed))
	select {
	case ev := <-sent:
		assert.Equal(t, string(watch.Deleted), ev.Type)
	case <-time.After(5 * time.Second):
		t.Fatal("expected the change made after the subscription")
	}
}

// TestWatchWorkflowsFromListVersion covers the list/watch hand-off: a watch from a list's version
// is served by the hub only while the hub is still at exactly that version; a change in between
// sends the watch to Kubernetes from the list's version, which streams the change.
func TestWatchWorkflowsFromListVersion(t *testing.T) {
	s, ctx, native := syncedWorkflowServer(t)
	wf := hubTestWorkflow("hello-world-9tql2-test", "opaque-2")
	require.NoError(t, s.watchHub.Add(wf))
	list, err := s.ListWorkflows(ctx, &workflowpkg.WorkflowListRequest{Namespace: "test"})
	require.NoError(t, err)
	require.Equal(t, "opaque-2", list.ResourceVersion, "a list is labelled with the version its live rows were read at")

	t.Run("Exact version is served by the hub", func(t *testing.T) {
		watchCtx, cancel := context.WithCancel(ctx)
		sent := make(chan *workflowpkg.WorkflowWatchEvent, 16)
		done := startWatch(watchCtx, s, &workflowpkg.WatchWorkflowsRequest{
			Namespace:   "test",
			ListOptions: &metav1.ListOptions{ResourceVersion: list.ResourceVersion},
		}, sent)
		requireSubscribers(t, s, 1)
		assert.Equal(t, 0, native.count())
		finished := hubTestWorkflow("hello-world-9tql2-test", "opaque-3")
		finished.Status.Phase = v1alpha1.WorkflowSucceeded
		require.NoError(t, s.watchHub.Update(finished))
		select {
		case ev := <-sent:
			assert.Equal(t, string(watch.Modified), ev.Type)
			assert.Equal(t, "opaque-3", ev.Object.ResourceVersion)
		case <-time.After(5 * time.Second):
			t.Fatal("expected the change made after the subscription")
		}
		cancel()
		select {
		case err := <-done:
			assert.NoError(t, err)
		case <-time.After(5 * time.Second):
			t.Fatal("watch did not end")
		}
		require.Eventually(t, func() bool { return s.watchHub.subscriberCount() == 0 }, 5*time.Second, 10*time.Millisecond)
	})

	t.Run("Change between list and watch goes to Kubernetes", func(t *testing.T) {
		missed := hubTestWorkflow("hello-world-9tql2-test", "opaque-3")
		missed.Status.Phase = v1alpha1.WorkflowSucceeded
		require.NoError(t, s.watchHub.Update(missed))

		watchCtx, cancel := context.WithCancel(ctx)
		sent := make(chan *workflowpkg.WorkflowWatchEvent, 16)
		done := startWatch(watchCtx, s, &workflowpkg.WatchWorkflowsRequest{
			Namespace:   "test",
			ListOptions: &metav1.ListOptions{ResourceVersion: list.ResourceVersion},
		}, sent)
		require.Eventually(t, func() bool { return native.count() == 1 }, 5*time.Second, 10*time.Millisecond)
		require.Equal(t, 0, s.watchHub.subscriberCount(), "the hub cannot serve a version it has moved on from")
		assert.Equal(t, "opaque-2", native.request(0).ResourceVersion)
		assert.Contains(t, native.request(0).LabelSelector, common.LabelKeyControllerInstanceID)
		// Kubernetes streams the change the hub applied after the list.
		native.watchers[0].events <- watch.Event{Type: watch.Modified, Object: missed}
		select {
		case ev := <-sent:
			assert.Equal(t, string(watch.Modified), ev.Type)
			assert.Equal(t, v1alpha1.WorkflowSucceeded, ev.Object.Status.Phase)
		case <-time.After(5 * time.Second):
			t.Fatal("expected the change missing from the list")
		}
		cancel()
		select {
		case err := <-done:
			assert.NoError(t, err)
		case <-time.After(5 * time.Second):
			t.Fatal("watch did not end")
		}
	})
}

func TestWatchWorkflowsDenied(t *testing.T) {
	s, ctx, native := syncedWorkflowServer(t)
	denied := fake.NewClientset()
	denied.PrependReactor("create", "selfsubjectaccessreviews", func(action ktesting.Action) (bool, runtime.Object, error) {
		return true, &authorizationv1.SelfSubjectAccessReview{Status: authorizationv1.SubjectAccessReviewStatus{Allowed: false}}, nil
	})
	ctx = context.WithValue(ctx, auth.KubeKey, denied)
	for _, resourceVersion := range []string{"", hubVersion} {
		done := startWatch(ctx, s, &workflowpkg.WatchWorkflowsRequest{Namespace: "test", ListOptions: &metav1.ListOptions{ResourceVersion: resourceVersion}}, make(chan *workflowpkg.WorkflowWatchEvent, 1))
		select {
		case err := <-done:
			assert.Equal(t, codes.PermissionDenied, status.Code(err), resourceVersion)
		case <-time.After(5 * time.Second):
			t.Fatal("watch did not end")
		}
	}
	assert.Equal(t, 0, s.watchHub.subscriberCount())
	assert.Equal(t, 0, native.count())
}

// TestWatchWorkflowsReconnectsFromLastVersion covers the end of a hub stream: the client re-watches
// from the last version it processed, and the server streams from Kubernetes at that version.
func TestWatchWorkflowsReconnectsFromLastVersion(t *testing.T) {
	s, ctx, native := syncedWorkflowServer(t)
	// The stream's consumer reads slowly, so the hub's buffer for the subscriber overflows however
	// quickly the server reads: one event is in flight, the buffer holds the rest.
	sent := make(chan *workflowpkg.WorkflowWatchEvent)
	var last *workflowpkg.WorkflowWatchEvent
	drained := make(chan struct{})
	done := startWatch(ctx, s, &workflowpkg.WatchWorkflowsRequest{Namespace: "test"}, sent)
	requireSubscribers(t, s, 1)
	// Nobody reads the stream until the burst is over.
	for i := range watchHubSubscriberBuffer + 2 {
		require.NoError(t, s.watchHub.Add(hubTestWorkflow(fmt.Sprintf("run-%d", i), fmt.Sprintf("opaque-%d", i))))
	}
	go func() {
		for ev := range sent {
			last = ev
		}
		close(drained)
	}()
	select {
	case err := <-done:
		assert.Equal(t, codes.ResourceExhausted, status.Code(err))
	case <-time.After(5 * time.Second):
		t.Fatal("an overflowing subscriber must be detached")
	}
	close(sent)
	<-drained
	require.NotNil(t, last)
	before := native.count()
	reconnected := make(chan *workflowpkg.WorkflowWatchEvent, 1)
	done = startWatch(ctx, s, &workflowpkg.WatchWorkflowsRequest{
		Namespace:   "test",
		ListOptions: &metav1.ListOptions{ResourceVersion: last.Object.ResourceVersion},
	}, reconnected)
	require.Eventually(t, func() bool { return native.count() == before+1 }, 5*time.Second, 10*time.Millisecond)
	require.Equal(t, last.Object.ResourceVersion, native.request(before).ResourceVersion)
	late := hubTestWorkflow("run-late", "opaque-late")
	native.watchers[before].events <- watch.Event{Type: watch.Added, Object: late}
	select {
	case ev := <-reconnected:
		assert.Equal(t, "run-late", ev.Object.Name)
	case <-time.After(5 * time.Second):
		t.Fatal("expected the change the overflow lost")
	}
}

// TestWatchWorkflowsExpiredVersionRequiresList covers a version Kubernetes no longer holds: the
// stream ends, and a client that lists again receives a version the hub serves.
func TestWatchWorkflowsExpiredVersionRequiresList(t *testing.T) {
	s, ctx, native := syncedWorkflowServer(t)
	sent := make(chan *workflowpkg.WorkflowWatchEvent, 1)
	done := startWatch(ctx, s, &workflowpkg.WatchWorkflowsRequest{
		Namespace:   "test",
		ListOptions: &metav1.ListOptions{ResourceVersion: "opaque-stale"},
	}, sent)
	require.Eventually(t, func() bool { return native.count() == 1 }, 5*time.Second, 10*time.Millisecond)
	native.watchers[0].events <- watch.Event{Type: watch.Error, Object: &metav1.Status{
		Status: metav1.StatusFailure, Code: http.StatusGone, Reason: metav1.StatusReasonExpired, Message: "too old resource version: 1",
	}}
	select {
	case err := <-done:
		require.Error(t, err)
		assert.Contains(t, err.Error(), "too old resource version")
	case <-time.After(5 * time.Second):
		t.Fatal("watch did not end")
	}
	// A client that starts over watches from the present, which the hub serves.
	startWatch(ctx, s, &workflowpkg.WatchWorkflowsRequest{Namespace: "test"}, sent)
	requireSubscribers(t, s, 1)
	assert.Equal(t, 1, native.count(), "no further Kubernetes watch is needed")
}

func namedWatchRequest(namespace, name, resourceVersion string) *workflowpkg.WatchWorkflowsRequest {
	return &workflowpkg.WatchWorkflowsRequest{
		Namespace:   namespace,
		ListOptions: &metav1.ListOptions{FieldSelector: util.GenerateFieldSelectorFromWorkflowName(name), ResourceVersion: resourceVersion},
	}
}

func TestWatchWorkflowsFieldSelectorsStayWithKubernetes(t *testing.T) {
	s, ctx, native := syncedWorkflowServer(t)
	// The name is one requirement among others: the hub evaluates a name only, so the whole
	// selector, the other requirements included, goes to Kubernetes unchanged.
	compound := "metadata.name=hello-world-9tql2-test,metadata.namespace!=other"
	sent := make(chan *workflowpkg.WorkflowWatchEvent, 1)
	watchCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	startWatch(watchCtx, s, &workflowpkg.WatchWorkflowsRequest{
		Namespace:   "test",
		ListOptions: &metav1.ListOptions{FieldSelector: compound, ResourceVersion: "0"},
	}, sent)
	require.Eventually(t, func() bool { return native.count() == 1 }, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, compound, native.request(0).FieldSelector)
	assert.Equal(t, 0, s.watchHub.subscriberCount())
}

func TestWatchWorkflowsSendInitialEvents(t *testing.T) {
	s, ctx, native := syncedWorkflowServer(t)
	require.NoError(t, s.watchHub.Add(hubTestWorkflow("run-1", "opaque-2")))

	t.Run("Explicitly false streams changes only", func(t *testing.T) {
		// A snapshot read would fail and redirect this stream to the native client.
		s.watchHub.lister = failedSnapshotLister{s.watchHub.lister}
		sent := make(chan *workflowpkg.WorkflowWatchEvent, 4)
		watchCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		var sendInitialEvents bool
		startWatch(watchCtx, s, &workflowpkg.WatchWorkflowsRequest{
			Namespace:   "test",
			ListOptions: &metav1.ListOptions{SendInitialEvents: &sendInitialEvents},
		}, sent)
		requireSubscribers(t, s, 1)
		assert.Equal(t, 0, native.count(), "the hub serves a stream without initial events")
		select {
		case ev := <-sent:
			t.Fatalf("no initial event is expected, got %s", ev.Type)
		case <-time.After(200 * time.Millisecond):
		}
		require.NoError(t, s.watchHub.Update(hubTestWorkflow("run-1", "opaque-3")))
		select {
		case ev := <-sent:
			assert.Equal(t, string(watch.Modified), ev.Type)
		case <-time.After(5 * time.Second):
			t.Fatal("expected the change after the subscription")
		}
	})

	t.Run("True asks for a bookmark the hub cannot send", func(t *testing.T) {
		watchCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		sendInitialEvents := true
		startWatch(watchCtx, s, &workflowpkg.WatchWorkflowsRequest{
			Namespace:   "test",
			ListOptions: &metav1.ListOptions{SendInitialEvents: &sendInitialEvents, ResourceVersionMatch: metav1.ResourceVersionMatchNotOlderThan},
		}, make(chan *workflowpkg.WorkflowWatchEvent, 1))
		require.Eventually(t, func() bool { return native.count() == 1 }, 5*time.Second, 10*time.Millisecond)
	})
}

type failedSnapshotLister struct{ store.WorkflowLister }

func (failedSnapshotLister) ListWorkflows(context.Context, string, string, string, string, metav1.ListOptions) (*v1alpha1.WorkflowList, error) {
	return nil, fmt.Errorf("snapshot unavailable")
}

func TestArchivedWatchNativeFallback(t *testing.T) {
	for _, mode := range []string{"disabled", "unsynced", "read failure", "label mismatch"} {
		t.Run(mode, func(t *testing.T) {
			s, ctx, native := syncedWorkflowServer(t)
			switch mode {
			case "unsynced":
				s.watchHub.synced.Store(false)
			case "read failure":
				s.watchHub.lister = failedSnapshotLister{s.watchHub.lister}
			default:
				s.watchHub = nil
			}
			record := hubTestWorkflow("archived-run", "old")
			s.wfArchive.(*mocks.WorkflowArchive).On("GetWorkflow", mock.Anything, "", "test", record.Name).Return(record, nil).Once()
			req := namedWatchRequest("test", record.Name, "0")
			if mode == "label mismatch" {
				req.ListOptions.LabelSelector = "team=core"
			}
			sent := make(chan *workflowpkg.WorkflowWatchEvent, 3)
			watchCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			done := startWatch(watchCtx, s, req, sent)
			require.Eventually(t, func() bool { return native.count() == 1 }, 5*time.Second, 10*time.Millisecond)
			live := hubTestWorkflow(record.Name, "new")
			live.UID = "recreated"
			live.Labels["team"] = "core"
			native.watchers[0].events <- watch.Event{Type: watch.Added, Object: live}
			native.watchers[0].Stop()
			require.Error(t, <-done)
			close(sent)
			var got []string
			for ev := range sent {
				assert.Equal(t, string(watch.Added), ev.Type)
				got = append(got, ev.Object.ResourceVersion)
			}
			if mode == "label mismatch" {
				assert.Equal(t, []string{"new"}, got)
			} else {
				assert.Equal(t, []string{"old", "new"}, got)
			}
		})
	}
}

// TestWatchWorkflowsNamedSnapshotAnnouncesOnlyWhatExists covers a single-workflow watch from the
// present. Its initial event is the workflow as it exists when the stream starts, never a version
// looked up earlier: a workflow deleted in between stays deleted, and an archived workflow is
// reported only when the cluster does not hold it and the archive's record matches the request.
func TestWatchWorkflowsNamedSnapshotAnnouncesOnlyWhatExists(t *testing.T) {
	s, ctx, native := syncedWorkflowServer(t)
	archive, ok := s.wfArchive.(*mocks.WorkflowArchive)
	require.True(t, ok)

	t.Run("Deleted after the lookup", func(t *testing.T) {
		// The cluster still returns the workflow to a get, but it is gone by the time the stream starts.
		sent := make(chan *workflowpkg.WorkflowWatchEvent, 2)
		watchCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		startWatch(watchCtx, s, namedWatchRequest("test", "hello-world-9tql2-test", "0"), sent)
		requireSubscribers(t, s, 1)
		select {
		case ev := <-sent:
			t.Fatalf("a deleted workflow must not be announced, got %s", ev.Type)
		case <-time.After(200 * time.Millisecond):
		}
		// The workflow is created again: that is the first event.
		require.NoError(t, s.watchHub.Add(hubTestWorkflow("hello-world-9tql2-test", "opaque-2")))
		select {
		case ev := <-sent:
			assert.Equal(t, string(watch.Added), ev.Type)
		case <-time.After(5 * time.Second):
			t.Fatal("expected the recreated workflow")
		}
	})

	for name, tc := range map[string]struct {
		labels    map[string]string
		selector  string
		announced bool
	}{
		"matching archive": {labels: map[string]string{common.LabelKeyControllerInstanceID: "my-instanceid", "team": "core"}, announced: true},
		"other label":      {labels: map[string]string{common.LabelKeyControllerInstanceID: "my-instanceid", "team": "other"}, selector: "team=core"},
		"other instance":   {labels: map[string]string{common.LabelKeyControllerInstanceID: "other-instanceid"}},
	} {
		t.Run("Archived: "+name, func(t *testing.T) {
			record := &v1alpha1.Workflow{ObjectMeta: metav1.ObjectMeta{
				Name: "archived-run", Namespace: "test", UID: "uid-archived", Labels: tc.labels,
			}}
			archive.On("GetWorkflow", mock.Anything, "", "test", "archived-run").Return(record, nil).Once()
			sent := make(chan *workflowpkg.WorkflowWatchEvent, 2)
			watchCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			req := namedWatchRequest("test", "archived-run", "0")
			req.ListOptions.LabelSelector = tc.selector
			startWatch(watchCtx, s, req, sent)
			requireSubscribers(t, s, 1)
			select {
			case ev := <-sent:
				require.True(t, tc.announced, "the archive record must not be announced")
				assert.Equal(t, string(watch.Added), ev.Type)
				assert.Equal(t, "uid-archived", string(ev.Object.UID))
			case <-time.After(200 * time.Millisecond):
				require.False(t, tc.announced, "the archive record is announced once")
			}
		})
	}
	assert.Equal(t, 0, native.count())
}

// TestListWorkflowsEmptyPageCarriesVersion covers a list that matches nothing: it still carries the
// version at which it was found empty, and a watch from that version receives what appears next.
func TestListWorkflowsEmptyPageCarriesVersion(t *testing.T) {
	s, ctx, native := syncedWorkflowServer(t)
	s.wfArchive.(*mocks.WorkflowArchive).On("ListWorkflows", mock.Anything, mock.Anything).Return(v1alpha1.Workflows{}, nil)
	list, err := s.ListWorkflows(ctx, &workflowpkg.WorkflowListRequest{
		Namespace:   "test",
		ListOptions: &metav1.ListOptions{LabelSelector: "team=core"},
	})
	require.NoError(t, err)
	assert.Empty(t, list.Items)
	require.Equal(t, hubVersion, list.ResourceVersion)

	// A matching workflow appears after the list: the hub has moved on, so the watch from the
	// list's version is streamed by Kubernetes from that version.
	appeared := hubTestWorkflow("run-1", "opaque-2")
	appeared.Labels["team"] = "core"
	require.NoError(t, s.watchHub.Add(appeared))
	sent := make(chan *workflowpkg.WorkflowWatchEvent, 2)
	watchCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	startWatch(watchCtx, s, &workflowpkg.WatchWorkflowsRequest{
		Namespace:   "test",
		ListOptions: &metav1.ListOptions{LabelSelector: "team=core", ResourceVersion: list.ResourceVersion},
	}, sent)
	require.Eventually(t, func() bool { return native.count() == 1 }, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, hubVersion, native.request(0).ResourceVersion)
	native.watchers[0].events <- watch.Event{Type: watch.Added, Object: appeared}
	select {
	case ev := <-sent:
		assert.Equal(t, "run-1", ev.Object.Name)
	case <-time.After(5 * time.Second):
		t.Fatal("expected the workflow that appeared after the list")
	}
}

// TestWatchWorkflowsRelistEndsStreamAndClientConverges covers a reflector relist: the hub ends the
// stream rather than invent events, and the client's set matches a fresh list once it re-watches
// from the last version it saw.
func TestWatchWorkflowsRelistEndsStreamAndClientConverges(t *testing.T) {
	s, ctx, native := syncedWorkflowServer(t)
	s.wfArchive.(*mocks.WorkflowArchive).On("ListWorkflows", mock.Anything, mock.Anything).Return(v1alpha1.Workflows{}, nil)
	require.NoError(t, s.watchHub.Add(hubTestWorkflow("run-0", "opaque-1")))
	require.NoError(t, s.watchHub.Add(hubTestWorkflow("run-1", "opaque-2")))
	list, err := s.ListWorkflows(ctx, &workflowpkg.WorkflowListRequest{Namespace: "test"})
	require.NoError(t, err)
	require.Len(t, list.Items, 2)
	held := map[string]string{"run-0": "opaque-1", "run-1": "opaque-2"}

	sent := make(chan *workflowpkg.WorkflowWatchEvent, 16)
	watchCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := startWatch(watchCtx, s, &workflowpkg.WatchWorkflowsRequest{
		Namespace:   "test",
		ListOptions: &metav1.ListOptions{ResourceVersion: list.ResourceVersion},
	}, sent)
	requireSubscribers(t, s, 1)

	// The reflector's watch restarts and its relist lands at another version: a workflow has
	// changed and another has been deleted in between, and the hub never saw those events.
	require.NoError(t, s.watchHub.Replace([]any{hubTestWorkflow("run-1", "opaque-4"), hubTestWorkflow("run-2", "opaque-4")}, "opaque-4"))
	select {
	case err := <-done:
		assert.Equal(t, codes.ResourceExhausted, status.Code(err))
	case <-time.After(5 * time.Second):
		t.Fatal("the relist must end the stream")
	}
	assert.Empty(t, sent, "the hub invents no events for a relist")
	assert.Equal(t, 0, s.watchHub.subscriberCount())

	// The client, which processed no event, re-watches from the version of its list; Kubernetes
	// streams the changes the hub skipped from there.
	done = startWatch(watchCtx, s, &workflowpkg.WatchWorkflowsRequest{
		Namespace:   "test",
		ListOptions: &metav1.ListOptions{ResourceVersion: list.ResourceVersion},
	}, sent)
	require.Eventually(t, func() bool { return native.count() == 1 }, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, list.ResourceVersion, native.request(0).ResourceVersion)
	for _, ev := range []watch.Event{
		{Type: watch.Deleted, Object: hubTestWorkflow("run-0", "opaque-3")},
		{Type: watch.Modified, Object: hubTestWorkflow("run-1", "opaque-4")},
		{Type: watch.Added, Object: hubTestWorkflow("run-2", "opaque-4")},
	} {
		native.watchers[0].events <- ev
		update := <-sent
		if ev.Type == watch.Deleted {
			delete(held, update.Object.Name)
		} else {
			held[update.Object.Name] = update.Object.ResourceVersion
		}
	}
	cancel()

	fresh, err := s.ListWorkflows(ctx, &workflowpkg.WorkflowListRequest{Namespace: "test"})
	require.NoError(t, err)
	freshSet := map[string]string{}
	for _, wf := range fresh.Items {
		freshSet[wf.Name] = wf.ResourceVersion
	}
	assert.Equal(t, freshSet, held)
	assert.Equal(t, map[string]string{"run-1": "opaque-4", "run-2": "opaque-4"}, held)
}

type pageOffloadRecord struct {
	namespace string
	pair      sqldb.UUIDVersion
	nodes     v1alpha1.Nodes
}

type pageOffloadRequest struct {
	namespace string
	pairs     []sqldb.UUIDVersion
}

// pageOffloadRepo stands in for the SQL repository. It answers the bulk reader exactly, records
// every requested pair and every decoded record, and fails the test if the namespace-wide List is
// used.
type pageOffloadRepo struct {
	mu       sync.Mutex
	records  []pageOffloadRecord
	requests []pageOffloadRequest
	decoded  []sqldb.UUIDVersion
	lists    int
}

var _ sqldb.OffloadNodeStatusBulkReader = (*pageOffloadRepo)(nil)

func (r *pageOffloadRepo) IsEnabled() bool { return true }

func (r *pageOffloadRepo) List(context.Context, string) (map[sqldb.UUIDVersion]v1alpha1.Nodes, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lists++
	return nil, fmt.Errorf("the namespace-wide offload List must not be used for a page")
}

func (r *pageOffloadRepo) ListByUIDVersions(_ context.Context, namespace string, versions []sqldb.UUIDVersion) (map[sqldb.UUIDVersion]v1alpha1.Nodes, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requests = append(r.requests, pageOffloadRequest{namespace: namespace, pairs: slices.Clone(versions)})
	wanted := make(map[sqldb.UUIDVersion]bool, len(versions))
	for _, version := range versions {
		wanted[version] = true
	}
	nodes := make(map[sqldb.UUIDVersion]v1alpha1.Nodes)
	for _, record := range r.records {
		if record.namespace == namespace && wanted[record.pair] {
			nodes[record.pair] = record.nodes
			r.decoded = append(r.decoded, record.pair)
		}
	}
	return nodes, nil
}

func (r *pageOffloadRepo) Get(context.Context, string, string) (v1alpha1.Nodes, error) {
	return nil, sqldb.ErrOffloadNotSupported
}

func (r *pageOffloadRepo) Save(context.Context, string, string, v1alpha1.Nodes) (string, error) {
	return "", sqldb.ErrOffloadNotSupported
}

func (r *pageOffloadRepo) Delete(context.Context, string, string) error {
	return sqldb.ErrOffloadNotSupported
}

func (r *pageOffloadRepo) ListOldOffloads(context.Context, string) (map[string][]string, error) {
	return nil, sqldb.ErrOffloadNotSupported
}

func offloadedPageWorkflow(name, namespace, uid, version string) *v1alpha1.Workflow {
	return &v1alpha1.Workflow{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, UID: k8stypes.UID(uid)},
		Status:     v1alpha1.WorkflowStatus{OffloadNodeStatusVersion: version},
	}
}

// TestHydrateOffloadPage checks that a page reads exactly its own offloaded workflows: another
// version of the same uid, another workflow of the namespace, and the same pair in another
// namespace are not read, and a pair without a record keeps its workflow and offload version.
func TestHydrateOffloadPage(t *testing.T) {
	repo := &pageOffloadRepo{records: []pageOffloadRecord{
		{namespace: "team-00", pair: sqldb.UUIDVersion{UID: "uid-a", Version: "v2"}, nodes: v1alpha1.Nodes{"a": {ID: "a"}}},
		{namespace: "team-00", pair: sqldb.UUIDVersion{UID: "uid-a", Version: "v1"}, nodes: v1alpha1.Nodes{"older": {ID: "older"}}},
		{namespace: "team-00", pair: sqldb.UUIDVersion{UID: "uid-b", Version: "v2"}, nodes: v1alpha1.Nodes{"b": {ID: "b"}}},
		{namespace: "team-00", pair: sqldb.UUIDVersion{UID: "uid-unrelated", Version: "v1"}, nodes: v1alpha1.Nodes{"unrelated": {ID: "unrelated"}}},
		{namespace: "team-01", pair: sqldb.UUIDVersion{UID: "uid-c", Version: "v3"}, nodes: v1alpha1.Nodes{"wrong-namespace": {ID: "wrong-namespace"}}},
		{namespace: "team-00", pair: sqldb.UUIDVersion{UID: "uid-d", Version: "v1"}, nodes: v1alpha1.Nodes{"team-00": {ID: "team-00"}}},
		{namespace: "team-01", pair: sqldb.UUIDVersion{UID: "uid-d", Version: "v1"}, nodes: v1alpha1.Nodes{"team-01": {ID: "team-01"}}},
	}}
	server := &workflowServer{offloadNodeStatusRepo: repo}
	inline := &v1alpha1.Workflow{
		ObjectMeta: metav1.ObjectMeta{Name: "inline", Namespace: "team-00", UID: k8stypes.UID("uid-inline")},
		Status:     v1alpha1.WorkflowStatus{Nodes: v1alpha1.Nodes{"inline": {ID: "inline"}}},
	}
	wfs := v1alpha1.Workflows{
		*offloadedPageWorkflow("a", "team-00", "uid-a", "v2"),
		*offloadedPageWorkflow("b", "team-00", "uid-b", "v2"),
		*offloadedPageWorkflow("c", "team-00", "uid-c", "v3"),
		*offloadedPageWorkflow("d0", "team-00", "uid-d", "v1"),
		*offloadedPageWorkflow("d1", "team-01", "uid-d", "v1"),
		*inline,
	}

	require.NoError(t, server.hydrateOffloadPage(baselineCaller(t, v1alpha.NewClientset()), wfs))

	assert.Equal(t, v1alpha1.Nodes{"a": {ID: "a"}}, wfs[0].Status.Nodes)
	assert.Equal(t, v1alpha1.Nodes{"b": {ID: "b"}}, wfs[1].Status.Nodes)
	// The record of uid-c at team-01 must not hydrate the team-00 workflow of the same pair.
	assert.Nil(t, wfs[2].Status.Nodes)
	assert.Equal(t, "v3", wfs[2].Status.OffloadNodeStatusVersion)
	assert.Equal(t, v1alpha1.Nodes{"team-00": {ID: "team-00"}}, wfs[3].Status.Nodes)
	assert.Equal(t, v1alpha1.Nodes{"team-01": {ID: "team-01"}}, wfs[4].Status.Nodes)
	assert.Equal(t, v1alpha1.Nodes{"inline": {ID: "inline"}}, wfs[5].Status.Nodes)

	require.Len(t, repo.requests, 2)
	slices.SortFunc(repo.requests, func(a, b pageOffloadRequest) int { return strings.Compare(a.namespace, b.namespace) })
	assert.Equal(t, "team-00", repo.requests[0].namespace)
	assert.ElementsMatch(t, []sqldb.UUIDVersion{{UID: "uid-a", Version: "v2"}, {UID: "uid-b", Version: "v2"}, {UID: "uid-c", Version: "v3"}, {UID: "uid-d", Version: "v1"}}, repo.requests[0].pairs)
	assert.Equal(t, "team-01", repo.requests[1].namespace)
	assert.Equal(t, []sqldb.UUIDVersion{{UID: "uid-d", Version: "v1"}}, repo.requests[1].pairs)
	// Only the records the page holds are decoded: not the older uid-a version, not the unrelated
	// workflow, and not the wrong-namespace uid-c record.
	assert.ElementsMatch(t, []sqldb.UUIDVersion{{UID: "uid-a", Version: "v2"}, {UID: "uid-b", Version: "v2"}, {UID: "uid-d", Version: "v1"}, {UID: "uid-d", Version: "v1"}}, repo.decoded)
	assert.Zero(t, repo.lists)
}

// TestHydrateOffloadPageReadsNothing checks that a page without offloaded workflows, or without
// workflows at all, makes no offload read.
func TestHydrateOffloadPageReadsNothing(t *testing.T) {
	repo := &pageOffloadRepo{}
	server := &workflowServer{offloadNodeStatusRepo: repo}
	ctx := baselineCaller(t, v1alpha.NewClientset())
	require.NoError(t, server.hydrateOffloadPage(ctx, nil))
	require.NoError(t, server.hydrateOffloadPage(ctx, v1alpha1.Workflows{{
		ObjectMeta: metav1.ObjectMeta{Name: "inline", Namespace: "team-00"},
		Status:     v1alpha1.WorkflowStatus{Nodes: v1alpha1.Nodes{"inline": {ID: "inline"}}},
	}}))
	assert.Empty(t, repo.requests)
	assert.Zero(t, repo.lists)
}

// newOffloadPageServer serves a store holding workflows with a page offload repository.
func newOffloadPageServer(t *testing.T, repo sqldb.OffloadNodeStatusRepo, workflows ...*v1alpha1.Workflow) (*workflowServer, context.Context) {
	t.Helper()
	instanceID := instanceid.NewService("page-instanceid")
	wfStore, err := store.NewSQLiteStore(instanceID)
	require.NoError(t, err)
	t.Cleanup(func() { _ = wfStore.Close() })
	for _, wf := range workflows {
		labels := wf.GetLabels()
		if labels == nil {
			labels = map[string]string{}
			wf.SetLabels(labels)
		}
		labels[common.LabelKeyControllerInstanceID] = "page-instanceid"
		require.NoError(t, wfStore.Add(wf))
	}
	wfClient := v1alpha.NewClientset()
	ctx := baselineCaller(t, wfClient)
	server := NewServer(ctx, instanceID, repo, newBaselineArchive(), wfClient, wfStore, wfStore,
		workflowtemplate.NewClientStore(), clusterworkflowtemplate.NewClientStore(), nil, nil, nil).(*workflowServer)
	return server, ctx
}

// TestListWorkflowsHydratesOnlyThePageOffloads checks the list request itself: nodes excluded from
// the fields read nothing, a full page reads its own offloads once, and a page of inline workflows
// reads none.
func TestListWorkflowsHydratesOnlyThePageOffloads(t *testing.T) {
	repo := &pageOffloadRepo{records: []pageOffloadRecord{
		{namespace: "team-00", pair: sqldb.UUIDVersion{UID: "uid-a", Version: "v2"}, nodes: v1alpha1.Nodes{"a": {ID: "a"}}},
		{namespace: "team-00", pair: sqldb.UUIDVersion{UID: "uid-b", Version: "v2"}, nodes: v1alpha1.Nodes{"b": {ID: "b"}}},
	}}
	server, ctx := newOffloadPageServer(t, repo,
		offloadedPageWorkflow("a", "team-00", "uid-a", "v2"),
		offloadedPageWorkflow("b", "team-00", "uid-b", "v2"),
		offloadedPageWorkflow("missing", "team-00", "uid-missing", "v1"),
	)

	t.Run("excluded nodes read no offloads", func(t *testing.T) {
		list, err := server.ListWorkflows(ctx, &workflowpkg.WorkflowListRequest{
			Namespace: "team-00",
			Fields:    "metadata,items.metadata,items.status.phase,items.id",
		})
		require.NoError(t, err)
		require.Len(t, list.Items, 3)
		assert.Empty(t, repo.requests)
		assert.Zero(t, repo.lists)
	})

	t.Run("a full page reads its pairs once", func(t *testing.T) {
		list, err := server.ListWorkflows(ctx, &workflowpkg.WorkflowListRequest{Namespace: "team-00"})
		require.NoError(t, err)
		require.Len(t, list.Items, 3)
		require.Len(t, repo.requests, 1)
		assert.Equal(t, "team-00", repo.requests[0].namespace)
		assert.ElementsMatch(t, []sqldb.UUIDVersion{
			{UID: "uid-a", Version: "v2"},
			{UID: "uid-b", Version: "v2"},
			{UID: "uid-missing", Version: "v1"},
		}, repo.requests[0].pairs)
		for _, item := range list.Items {
			switch item.Name {
			case "a":
				assert.Equal(t, v1alpha1.Nodes{"a": {ID: "a"}}, item.Status.Nodes)
			case "b":
				assert.Equal(t, v1alpha1.Nodes{"b": {ID: "b"}}, item.Status.Nodes)
			case "missing":
				assert.Nil(t, item.Status.Nodes)
				assert.Equal(t, "v1", item.Status.OffloadNodeStatusVersion)
			}
		}
	})

	t.Run("inline workflows read no offloads", func(t *testing.T) {
		inlineRepo := &pageOffloadRepo{}
		inlineServer, inlineCtx := newOffloadPageServer(t, inlineRepo, &v1alpha1.Workflow{
			ObjectMeta: metav1.ObjectMeta{Name: "inline", Namespace: "team-00", UID: k8stypes.UID("uid-inline")},
			Status:     v1alpha1.WorkflowStatus{Nodes: v1alpha1.Nodes{"inline": {ID: "inline"}}},
		})
		list, err := inlineServer.ListWorkflows(inlineCtx, &workflowpkg.WorkflowListRequest{Namespace: "team-00"})
		require.NoError(t, err)
		require.Len(t, list.Items, 1)
		assert.Empty(t, inlineRepo.requests)
		assert.Zero(t, inlineRepo.lists)
	})
}

const projectionInstanceID = "projection-instanceid"

func TestCompactListFieldsSupported(t *testing.T) {
	for _, supported := range []string{
		"items.status.phase",
		"items.status.phase,items.status.startedAt,items.status.finishedAt",
		"metadata,items.metadata.name,items.metadata.creationTimestamp,items.status.finishedAt",
		"items.metadata.labels",
		"items.metadata.labels.app",
		"metadata,items.status.phase",
	} {
		assert.True(t, compactListFieldsSupported(supported), "%q should be served from a compact projection", supported)
	}
	for _, unsupported := range []string{
		"",
		"-items.status.nodes",
		"items",
		"items.spec",
		"items.spec.entrypoint,items.status.phase",
		"items.metadata",
		"items.metadata.annotations",
		"items.status",
		"items.status.nodes",
		"items.metadata.name,items.status.message",
	} {
		assert.False(t, compactListFieldsSupported(unsupported), "%q must use the full workflow rows", unsupported)
	}
}

// countingProjector is a SQLite store that records which read served each list page.
type countingProjector struct {
	*store.SQLiteStore
	projections atomic.Int64
	fullLists   atomic.Int64
}

func (s *countingProjector) ListWorkflowProjections(ctx context.Context, namespace, nameFilter, createdAfter, finishedBefore string, listOptions metav1.ListOptions) (v1alpha1.Workflows, error) {
	s.projections.Add(1)
	return s.SQLiteStore.ListWorkflowProjections(ctx, namespace, nameFilter, createdAfter, finishedBefore, listOptions)
}

func (s *countingProjector) ListWorkflows(ctx context.Context, namespace, nameFilter, createdAfter, finishedBefore string, listOptions metav1.ListOptions) (*v1alpha1.WorkflowList, error) {
	s.fullLists.Add(1)
	return s.SQLiteStore.ListWorkflows(ctx, namespace, nameFilter, createdAfter, finishedBefore, listOptions)
}

// fullOnlyStore is the same store without a compact read: it exposes no WorkflowProjector, so every
// list through it decodes the stored workflows exactly as before.
type fullOnlyStore struct {
	store.WorkflowStore
	inner *store.SQLiteStore
}

func (s *fullOnlyStore) ListWorkflows(ctx context.Context, namespace, nameFilter, createdAfter, finishedBefore string, listOptions metav1.ListOptions) (*v1alpha1.WorkflowList, error) {
	return s.inner.ListWorkflows(ctx, namespace, nameFilter, createdAfter, finishedBefore, listOptions)
}

func (s *fullOnlyStore) CountWorkflows(ctx context.Context, namespace, nameFilter, createdAfter, finishedBefore string, listOptions metav1.ListOptions) (int64, error) {
	return s.inner.CountWorkflows(ctx, namespace, nameFilter, createdAfter, finishedBefore, listOptions)
}

func (s *fullOnlyStore) WorkflowsByUID(ctx context.Context, uids []k8stypes.UID) (v1alpha1.Workflows, error) {
	return s.inner.WorkflowsByUID(ctx, uids)
}

// projectionFixture holds live workflows in two namespaces, with equal and missing start times and
// fields only the stored JSON carries.
func projectionFixture(t *testing.T) []*v1alpha1.Workflow {
	t.Helper()
	base := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	makeWorkflow := func(uid, namespace string, started metav1.Time, phase v1alpha1.WorkflowPhase) *v1alpha1.Workflow {
		return &v1alpha1.Workflow{
			ObjectMeta: metav1.ObjectMeta{
				UID:               k8stypes.UID(uid),
				Name:              "run-" + uid,
				Namespace:         namespace,
				ResourceVersion:   "rv-" + uid,
				CreationTimestamp: started,
				Labels: map[string]string{
					common.LabelKeyControllerInstanceID: projectionInstanceID,
					common.LabelKeyWorkflowTemplate:     "template-" + uid,
					"app":                               "parity",
				},
				Annotations: map[string]string{
					"workflows.argoproj.io/title": "title-" + uid,
					"not-projected":               "annotation-" + uid,
				},
			},
			Spec: v1alpha1.WorkflowSpec{Entrypoint: "entry-" + uid},
			Status: v1alpha1.WorkflowStatus{
				Phase:     phase,
				StartedAt: started,
				Nodes:     v1alpha1.Nodes{"node": {ID: "node-" + uid}},
			},
		}
	}
	started := func(offset time.Duration) metav1.Time {
		if offset == 0 {
			return metav1.Time{}
		}
		return metav1.NewTime(base.Add(offset))
	}
	a := makeWorkflow("uid-a", "team-00", started(0), v1alpha1.WorkflowRunning)
	b := makeWorkflow("uid-b", "team-00", started(0), v1alpha1.WorkflowSucceeded)
	b.Status.FinishedAt = metav1.NewTime(base.Add(time.Hour))
	d := makeWorkflow("uid-d", "team-00", started(-2*time.Hour), v1alpha1.WorkflowFailed)
	d.Status.FinishedAt = metav1.NewTime(base.Add(-time.Hour))
	missing := makeWorkflow("uid-c", "team-00", metav1.Time{}, v1alpha1.WorkflowPending)
	other := makeWorkflow("uid-e", "team-01", started(-time.Hour), v1alpha1.WorkflowRunning)
	return []*v1alpha1.Workflow{a, b, missing, d, other}
}

// newProjectionServers builds two servers over the same fixture: one that may serve supported masks
// from the store's compact read, and one that cannot, so the full read is the reference.
func newProjectionServers(t *testing.T, archive sqldb.WorkflowArchive) (projected, full *workflowServer, counting *countingProjector, ctx context.Context) {
	t.Helper()
	instanceIDService := instanceid.NewService(projectionInstanceID)
	inner, err := store.NewSQLiteStore(instanceIDService)
	require.NoError(t, err)
	t.Cleanup(func() { _ = inner.Close() })
	for _, wf := range projectionFixture(t) {
		require.NoError(t, inner.Add(wf))
	}
	counting = &countingProjector{SQLiteStore: inner}
	wfClient := v1alpha.NewClientset()
	ctx = baselineCaller(t, wfClient)
	noNodes := &pageOffloadRepo{}
	namespaceAll := metav1.NamespaceAll
	newFor := func(lister store.WorkflowLister, wfStore store.WorkflowStore) *workflowServer {
		return NewServer(ctx, instanceIDService, noNodes, archive, wfClient, lister, wfStore,
			workflowtemplate.NewClientStore(), clusterworkflowtemplate.NewClientStore(), nil, &namespaceAll, nil).(*workflowServer)
	}
	projected = newFor(counting, counting)
	fallback := &fullOnlyStore{WorkflowStore: inner, inner: inner}
	full = newFor(fallback, fallback)
	return projected, full, counting, ctx
}

// TestListWorkflowsProjectsSupportedFields checks that every supported mask returns exactly the list
// the full read returns, for the same authorization and filters, while the page was actually served
// by the compact read: no stored JSON was decoded and no offloaded node status was hydrated.
func TestListWorkflowsProjectsSupportedFields(t *testing.T) {
	masks := map[string]string{
		"cli name fields":     "metadata,items.metadata.name,items.metadata.creationTimestamp,items.status.finishedAt",
		"identity and status": "items.metadata.name,items.metadata.namespace,items.metadata.uid,items.metadata.resourceVersion,items.metadata.creationTimestamp,items.metadata.labels,items.status.phase,items.status.startedAt,items.status.finishedAt",
		"labels and phase":    "items.metadata.labels,items.status.phase",
		"scoped page":         "items.status.phase,items.metadata.name,items.status.startedAt",
	}
	for name, mask := range masks {
		t.Run(name, func(t *testing.T) {
			projected, full, counting, ctx := newProjectionServers(t, newBaselineArchive())
			request := func() *workflowpkg.WorkflowListRequest {
				return &workflowpkg.WorkflowListRequest{Namespace: "team-00", Fields: mask, ListOptions: &metav1.ListOptions{Limit: 2}}
			}
			want, err := full.ListWorkflows(ctx, request())
			require.NoError(t, err)
			got, err := projected.ListWorkflows(ctx, request())
			require.NoError(t, err)

			assert.Equal(t, want, got)
			assert.Equal(t, int64(1), counting.projections.Load(), "the page should be served by the compact read")
			assert.Zero(t, counting.fullLists.Load(), "a projected page must not decode the stored workflows")
			// The fixture holds node status and spec; neither can have been read for this page.
			for _, item := range got.Items {
				assert.Empty(t, item.Spec.Entrypoint)
				assert.Empty(t, item.Status.Nodes)
			}
		})
	}
}

// TestListWorkflowsProjectionPreservesTotals checks that a projected page keeps the upstream
// metadata: the continuation, the remaining item count and the resourceVersion do not depend on how
// the page's rows were read.
func TestListWorkflowsProjectionPreservesTotals(t *testing.T) {
	projected, full, counting, ctx := newProjectionServers(t, newBaselineArchive())
	request := func() *workflowpkg.WorkflowListRequest {
		return &workflowpkg.WorkflowListRequest{
			Namespace:   "team-00",
			Fields:      "metadata,items.metadata.name,items.status.phase",
			ListOptions: &metav1.ListOptions{Limit: 1, FieldSelector: "ext.showRemainingItemCount=true"},
		}
	}
	want, err := full.ListWorkflows(ctx, request())
	require.NoError(t, err)
	got, err := projected.ListWorkflows(ctx, request())
	require.NoError(t, err)

	assert.Equal(t, want.ListMeta, got.ListMeta)
	assert.Equal(t, want.Items, got.Items)
	require.NotNil(t, got.RemainingItemCount)
	assert.Equal(t, int64(3), *got.RemainingItemCount)
	assert.Equal(t, "1", got.Continue)
	assert.Equal(t, int64(1), counting.projections.Load())
}

// TestListWorkflowsArchivePageProjectsLiveRows checks the mixed source of a page that reaches the
// archive: its live rows are still read compactly, while the archived rows it appends are read in
// full, because the archive has no compact read. The page a supported mask selects is unchanged.
func TestListWorkflowsArchivePageProjectsLiveRows(t *testing.T) {
	archived := &v1alpha1.Workflow{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "run-archived",
			Namespace:         "team-00",
			UID:               k8stypes.UID("uid-archived"),
			CreationTimestamp: metav1.NewTime(time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC)),
		},
		Spec:   v1alpha1.WorkflowSpec{Entrypoint: "archived-entry"},
		Status: v1alpha1.WorkflowStatus{Phase: v1alpha1.WorkflowSucceeded, FinishedAt: metav1.NewTime(time.Date(2026, 4, 1, 11, 0, 0, 0, time.UTC))},
	}
	archive := &baselineArchive{WorkflowArchive: &mocks.WorkflowArchive{}}
	archive.On("CountWorkflows", mock.Anything, mock.Anything).Return(int64(1), nil)
	archive.On("ListWorkflows", mock.Anything, mock.Anything).Return(v1alpha1.Workflows{*archived}, nil)
	archive.On("HasMoreWorkflows", mock.Anything, mock.Anything).Return(false, nil)

	projected, full, counting, ctx := newProjectionServers(t, archive)
	request := func() *workflowpkg.WorkflowListRequest {
		return &workflowpkg.WorkflowListRequest{
			Namespace:   "team-00",
			Fields:      "metadata,items.metadata.name,items.status.phase",
			ListOptions: &metav1.ListOptions{Limit: 10},
		}
	}
	want, err := full.ListWorkflows(ctx, request())
	require.NoError(t, err)
	got, err := projected.ListWorkflows(ctx, request())
	require.NoError(t, err)

	assert.Equal(t, want, got)
	assert.Len(t, got.Items, 5)
	assert.Equal(t, int64(1), counting.projections.Load(), "the live rows of a page reaching the archive are still projected")
	assert.Zero(t, counting.fullLists.Load(), "the stored live workflows are never decoded for a supported mask")
}

// TestListWorkflowsUnsupportedFieldsUseFullRows checks the mask fallback: a mask that selects the
// spec, the annotations or node status is served by the full read.
func TestListWorkflowsUnsupportedFieldsUseFullRows(t *testing.T) {
	for _, mask := range []string{
		"items.spec,items.status.phase",
		"items.metadata,items.status.phase",
		"-items.status.nodes",
	} {
		t.Run(mask, func(t *testing.T) {
			projected, full, counting, ctx := newProjectionServers(t, newBaselineArchive())
			request := func() *workflowpkg.WorkflowListRequest {
				return &workflowpkg.WorkflowListRequest{Namespace: "team-00", Fields: mask, ListOptions: &metav1.ListOptions{Limit: 2}}
			}
			want, err := full.ListWorkflows(ctx, request())
			require.NoError(t, err)
			got, err := projected.ListWorkflows(ctx, request())
			require.NoError(t, err)

			assert.Equal(t, want, got)
			assert.Zero(t, counting.projections.Load())
			assert.Equal(t, int64(1), counting.fullLists.Load())
			if mask == "items.spec,items.status.phase" {
				require.NotEmpty(t, got.Items)
				for _, item := range got.Items {
					assert.NotEmpty(t, item.Spec.Entrypoint)
				}
			}
		})
	}
}

const countBudgetInstanceID = "count-budget-instanceid"

// countBudgetLister is the store a list request reads. It counts the full reads, the projection
// reads and the counts, so a test can state exactly which reads a page costs.
type countBudgetLister struct {
	*store.SQLiteStore
	lists, projections, counts int
}

func (l *countBudgetLister) ListWorkflows(ctx context.Context, namespace, nameFilter, createdAfter, finishedBefore string, listOptions metav1.ListOptions) (*v1alpha1.WorkflowList, error) {
	l.lists++
	return l.SQLiteStore.ListWorkflows(ctx, namespace, nameFilter, createdAfter, finishedBefore, listOptions)
}

func (l *countBudgetLister) ListWorkflowProjections(ctx context.Context, namespace, nameFilter, createdAfter, finishedBefore string, listOptions metav1.ListOptions) (v1alpha1.Workflows, error) {
	l.projections++
	return l.SQLiteStore.ListWorkflowProjections(ctx, namespace, nameFilter, createdAfter, finishedBefore, listOptions)
}

func (l *countBudgetLister) CountWorkflows(ctx context.Context, namespace, nameFilter, createdAfter, finishedBefore string, listOptions metav1.ListOptions) (int64, error) {
	l.counts++
	return l.SQLiteStore.CountWorkflows(ctx, namespace, nameFilter, createdAfter, finishedBefore, listOptions)
}

// countBudgetArchive answers the archive reads a list request makes and records each request, so a
// test can tell a requested total from an unnecessary count.
type countBudgetArchive struct {
	*mocks.WorkflowArchive
	mu            sync.Mutex
	counts        int
	lists         int
	hasMores      int
	countRequests []sutils.ListOptions
	listRequests  []sutils.ListOptions
	rows          v1alpha1.Workflows
}

func newCountBudgetArchive(rows v1alpha1.Workflows) *countBudgetArchive {
	a := &countBudgetArchive{WorkflowArchive: &mocks.WorkflowArchive{}, rows: rows}
	a.On("IsEnabled").Return(true)
	return a
}

// matching is the archive rows the request's label selector selects, as the SQL archive applies
// it. The instance ID is part of the selector the server adds, and archived rows carry it too.
func (a *countBudgetArchive) matching(options sutils.ListOptions) v1alpha1.Workflows {
	matched := make(v1alpha1.Workflows, 0, len(a.rows))
	for _, wf := range a.rows {
		set := labels.Set(wf.Labels)
		matches := true
		for _, requirement := range options.LabelRequirements {
			if !requirement.Matches(set) {
				matches = false
				break
			}
		}
		if matches {
			matched = append(matched, wf)
		}
	}
	return matched
}

func (a *countBudgetArchive) CountWorkflows(_ context.Context, options sutils.ListOptions) (int64, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.counts++
	a.countRequests = append(a.countRequests, options)
	return int64(len(a.matching(options))), nil
}

// ListWorkflows answers like the SQL archive: a non-positive limit reads to the end, and the
// offset is a numeric row offset into the rows the selector matches.
func (a *countBudgetArchive) ListWorkflows(_ context.Context, options sutils.ListOptions) (v1alpha1.Workflows, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.lists++
	a.listRequests = append(a.listRequests, options)
	rows := a.matching(options)
	offset := max(options.Offset, 0)
	if offset >= len(rows) {
		return nil, nil
	}
	rows = rows[offset:]
	if options.Limit > 0 && len(rows) > options.Limit {
		rows = rows[:options.Limit]
	}
	return append(v1alpha1.Workflows(nil), rows...), nil
}

func (a *countBudgetArchive) HasMoreWorkflows(_ context.Context, options sutils.ListOptions) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.hasMores++
	return len(a.matching(options)) > max(options.Offset, 0)+max(options.Limit, 0), nil
}

func (a *countBudgetArchive) lastRequest(t *testing.T) sutils.ListOptions {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	require.NotEmpty(t, a.listRequests)
	return a.listRequests[len(a.listRequests)-1]
}

func (a *countBudgetArchive) lastCountRequest(t *testing.T) sutils.ListOptions {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	require.NotEmpty(t, a.countRequests)
	return a.countRequests[len(a.countRequests)-1]
}

// haveMores is how many continuation probes the archive served. A page that reads its archive rows
// learns its continuation from them, so only a live page full at the live boundary probes the
// archive on its own.
func (a *countBudgetArchive) haveMores() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.hasMores
}

// countBudgetFixture holds live workflows in one namespace and a store that counts its reads.
type countBudgetFixture struct {
	instanceIDService instanceid.Service
	store             *store.SQLiteStore
	lister            *countBudgetLister
	wfClient          *v1alpha.Clientset
	ctx               context.Context
	offloads          *mocks.OffloadNodeStatusRepo
	workflows         []*v1alpha1.Workflow
}

func newCountBudgetFixture(t *testing.T, live int) *countBudgetFixture {
	t.Helper()
	instanceIDService := instanceid.NewService(countBudgetInstanceID)
	inner, err := store.NewSQLiteStore(instanceIDService)
	require.NoError(t, err)
	t.Cleanup(func() { _ = inner.Close() })
	base := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	workflows := make([]*v1alpha1.Workflow, 0, live)
	for i := range live {
		started := metav1.NewTime(base.Add(-time.Duration(i) * time.Minute))
		wf := &v1alpha1.Workflow{
			ObjectMeta: metav1.ObjectMeta{
				UID:               k8stypes.UID(fmt.Sprintf("uid-%02d", i)),
				Name:              fmt.Sprintf("run-%02d", i),
				Namespace:         "team-00",
				ResourceVersion:   fmt.Sprintf("rv-%02d", i),
				CreationTimestamp: started,
				Labels:            map[string]string{common.LabelKeyControllerInstanceID: countBudgetInstanceID},
			},
			Status: v1alpha1.WorkflowStatus{Phase: v1alpha1.WorkflowSucceeded, StartedAt: started},
		}
		require.NoError(t, inner.Add(wf))
		workflows = append(workflows, wf)
	}
	wfClient := v1alpha.NewClientset()
	offloads := &mocks.OffloadNodeStatusRepo{}
	offloads.On("IsEnabled").Return(false)
	return &countBudgetFixture{
		instanceIDService: instanceIDService,
		store:             inner,
		lister:            &countBudgetLister{SQLiteStore: inner},
		wfClient:          wfClient,
		ctx:               baselineCaller(t, wfClient),
		offloads:          offloads,
		workflows:         workflows,
	}
}

func (f *countBudgetFixture) server(archive sqldb.WorkflowArchive, lister store.WorkflowLister, wfStore store.WorkflowStore) *workflowServer {
	namespaceAll := metav1.NamespaceAll
	return NewServer(f.ctx, f.instanceIDService, f.offloads, archive, f.wfClient, lister, wfStore,
		workflowtemplate.NewClientStore(), clusterworkflowtemplate.NewClientStore(), nil, &namespaceAll, nil).(*workflowServer)
}

// labelLive sets a label on every live workflow, so a list can be scoped by a selector.
func (f *countBudgetFixture) labelLive(t *testing.T, key, value string) {
	t.Helper()
	for _, wf := range f.workflows {
		wf.Labels[key] = value
		require.NoError(t, f.store.Update(wf))
	}
}

func countBudgetArchivedRows() v1alpha1.Workflows {
	base := time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC)
	rows := make(v1alpha1.Workflows, 0, 3)
	for i := range 3 {
		started := metav1.NewTime(base.Add(-time.Duration(i) * time.Minute))
		rows = append(rows, v1alpha1.Workflow{
			ObjectMeta: metav1.ObjectMeta{
				UID:               k8stypes.UID(fmt.Sprintf("archived-uid-%d", i)),
				Name:              fmt.Sprintf("archived-%d", i),
				Namespace:         "team-00",
				CreationTimestamp: started,
				Labels:            map[string]string{common.LabelKeyControllerInstanceID: countBudgetInstanceID},
			},
			Status: v1alpha1.WorkflowStatus{Phase: v1alpha1.WorkflowSucceeded, StartedAt: started},
		})
	}
	return rows
}

func listPageRequest(limit int64, continueToken string) *workflowpkg.WorkflowListRequest {
	return &workflowpkg.WorkflowListRequest{
		Namespace:   "team-00",
		ListOptions: &metav1.ListOptions{Limit: limit, Continue: continueToken},
	}
}

// TestListWorkflowsPagesWithoutCounts checks the page budget: a page that lies within the live
// workflows, and a page that ends exactly at their last one, are read without counting the scope or
// touching the archive. Only an offset past every live workflow, which has to be translated into
// the archive's numeric offset, is counted.
func TestListWorkflowsPagesWithoutCounts(t *testing.T) {
	f := newCountBudgetFixture(t, 5)
	archive := newCountBudgetArchive(nil)
	server := f.server(archive, f.lister, nil)

	first, err := server.ListWorkflows(f.ctx, listPageRequest(2, ""))
	require.NoError(t, err)
	require.Len(t, first.Items, 2)
	assert.Equal(t, "run-00", first.Items[0].Name)
	assert.Equal(t, "run-01", first.Items[1].Name)
	assert.Equal(t, "2", first.Continue)
	assert.Nil(t, first.RemainingItemCount)
	assert.Zero(t, f.lister.counts, "a page within the live workflows is not counted")
	assert.Equal(t, 1, f.lister.lists, "the page is read with one row beyond its limit")
	assert.Zero(t, archive.counts+archive.lists+archive.haveMores())

	second, err := server.ListWorkflows(f.ctx, listPageRequest(2, "2"))
	require.NoError(t, err)
	require.Len(t, second.Items, 2)
	assert.Equal(t, "run-02", second.Items[0].Name)
	assert.Equal(t, "run-03", second.Items[1].Name)
	assert.Equal(t, "4", second.Continue)
	assert.Zero(t, f.lister.counts)
	assert.Equal(t, 2, f.lister.lists)

	// A short live page ends at the last live workflow: the archive offset is zero, so its numeric
	// offset needs no count either, and an empty archive has no continuation.
	last, err := server.ListWorkflows(f.ctx, listPageRequest(2, "4"))
	require.NoError(t, err)
	require.Len(t, last.Items, 1)
	assert.Equal(t, "run-04", last.Items[0].Name)
	assert.Empty(t, last.Continue)
	assert.Zero(t, f.lister.counts)
	assert.Equal(t, 3, f.lister.lists)
	assert.Equal(t, 1, archive.lists)
	assert.Zero(t, archive.counts)

	// An empty live page at a later offset cannot say how many live workflows it skipped, so it is
	// counted once to translate the offset.
	beyond, err := server.ListWorkflows(f.ctx, listPageRequest(2, "8"))
	require.NoError(t, err)
	assert.Empty(t, beyond.Items)
	assert.Empty(t, beyond.Continue)
	assert.Equal(t, 1, f.lister.counts, "only the live/archive offset translation is counted")
	assert.Equal(t, 2, archive.lists)
	assert.Zero(t, archive.counts)
	assert.Zero(t, archive.haveMores())
}

// TestListWorkflowsArchivePageWithoutCounts checks a page that reaches the archive: the live page
// is read with one row beyond its limit, the archive with one row beyond its limit, and the
// continuation column is the numeric offset the next page starts at.
func TestListWorkflowsArchivePageWithoutCounts(t *testing.T) {
	f := newCountBudgetFixture(t, 5)
	archive := newCountBudgetArchive(countBudgetArchivedRows())
	server := f.server(archive, f.lister, nil)

	page, err := server.ListWorkflows(f.ctx, listPageRequest(2, "5"))
	require.NoError(t, err)
	require.Len(t, page.Items, 2)
	assert.Equal(t, "archived-0", page.Items[0].Name)
	assert.Equal(t, "archived-1", page.Items[1].Name)
	assert.Equal(t, "7", page.Continue)
	assert.Equal(t, 1, f.lister.counts, "the empty live page is counted to translate the offset")
	request := archive.lastRequest(t)
	assert.Equal(t, 0, request.Offset)
	assert.Equal(t, 3, request.Limit, "the archive is read with one row beyond the page")
	assert.Equal(t, 1, archive.lists)
	assert.Zero(t, archive.haveMores())

	// The last archived row fills the page without another one following it.
	tail, err := server.ListWorkflows(f.ctx, listPageRequest(2, "7"))
	require.NoError(t, err)
	require.Len(t, tail.Items, 1)
	assert.Equal(t, "archived-2", tail.Items[0].Name)
	assert.Empty(t, tail.Continue)
	assert.Equal(t, 2, f.lister.counts)
	request = archive.lastRequest(t)
	assert.Equal(t, 2, request.Offset)
	assert.Equal(t, 3, request.Limit)
	assert.Equal(t, 2, archive.lists)
}

// TestListWorkflowsFullLivePageProbesTheArchiveForContinuation covers the live boundary a page can
// land on exactly: the live rows fill the page and none follows them, so the continuation is the
// archive's first row, learned by a probe rather than a count of either source.
func TestListWorkflowsFullLivePageProbesTheArchiveForContinuation(t *testing.T) {
	f := newCountBudgetFixture(t, 2)
	archive := newCountBudgetArchive(countBudgetArchivedRows())
	server := f.server(archive, f.lister, nil)

	page, err := server.ListWorkflows(f.ctx, listPageRequest(2, ""))
	require.NoError(t, err)
	require.Len(t, page.Items, 2)
	assert.Equal(t, "2", page.Continue)
	assert.Zero(t, f.lister.counts)
	assert.Zero(t, archive.counts)
	assert.Zero(t, archive.lists, "the page itself holds no archived row")
	assert.Equal(t, 1, archive.haveMores(), "only the continuation probes the archive")

	next, err := server.ListWorkflows(f.ctx, listPageRequest(2, "2"))
	require.NoError(t, err)
	require.Len(t, next.Items, 2)
	assert.Equal(t, "archived-0", next.Items[0].Name)
	assert.Equal(t, "archived-1", next.Items[1].Name)
	assert.Equal(t, "4", next.Continue)
	assert.Equal(t, 1, f.lister.counts)
	assert.Equal(t, 1, archive.lists)
}

// TestListWorkflowsRemainingCountKeepsExactTotals checks that a requested total still covers both
// sources exactly, while the page and archive reads do not ask for an extra row they do not need.
func TestListWorkflowsRemainingCountKeepsExactTotals(t *testing.T) {
	f := newCountBudgetFixture(t, 5)
	archive := newCountBudgetArchive(countBudgetArchivedRows())
	server := f.server(archive, f.lister, nil)
	request := func(limit int64, continueToken string) *workflowpkg.WorkflowListRequest {
		r := listPageRequest(limit, continueToken)
		r.ListOptions.FieldSelector = "ext.showRemainingItemCount=true"
		return r
	}

	// The page lies within the live workflows: the exact total counts both sources, but the archive
	// is not read and its count is the only archive call.
	first, err := server.ListWorkflows(f.ctx, request(2, "1"))
	require.NoError(t, err)
	require.Len(t, first.Items, 2)
	require.NotNil(t, first.RemainingItemCount)
	assert.Equal(t, int64(5), *first.RemainingItemCount)
	assert.Equal(t, "3", first.Continue)
	assert.Equal(t, 1, f.lister.counts)
	assert.Equal(t, 1, archive.counts)
	assert.Zero(t, archive.lists, "a page within the live workflows does not read the archive")

	// The page reaches the archive: the exact remaining count spans both sources, and the archived
	// row is read with the exact limit the page needs.
	across, err := server.ListWorkflows(f.ctx, request(2, "4"))
	require.NoError(t, err)
	require.Len(t, across.Items, 2)
	require.NotNil(t, across.RemainingItemCount)
	assert.Equal(t, int64(2), *across.RemainingItemCount)
	assert.Equal(t, "6", across.Continue)
	assert.Equal(t, 2, f.lister.counts)
	assert.Equal(t, 2, archive.counts)
	require.Equal(t, 1, archive.lists)
	assert.Equal(t, 1, archive.lastRequest(t).Limit, "an exact total needs no extra archived row")
	countRequest := archive.lastCountRequest(t)
	assert.Zero(t, countRequest.Limit, "a requested total must not carry the page's limit")
	assert.Zero(t, countRequest.Offset, "a requested total must not carry the page's offset, which the archive would estimate")
}

// TestListWorkflowsDeepFilteredTotalsAreExact checks a requested total at a deep offset: the count
// is requested without the page's limit and offset, so the archive returns an exact number instead
// of the estimate its deep-offset count would produce, and the label selector still scopes it.
func TestListWorkflowsDeepFilteredTotalsAreExact(t *testing.T) {
	f := newCountBudgetFixture(t, 5)
	f.labelLive(t, "team", "core")
	base := time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC)
	archived := make(v1alpha1.Workflows, 0, 6)
	for i := range 6 {
		team := "core"
		if i >= 4 {
			team = "other"
		}
		started := metav1.NewTime(base.Add(-time.Duration(i) * time.Minute))
		archived = append(archived, v1alpha1.Workflow{
			ObjectMeta: metav1.ObjectMeta{
				UID:               k8stypes.UID(fmt.Sprintf("archived-uid-%d", i)),
				Name:              fmt.Sprintf("archived-%d", i),
				Namespace:         "team-00",
				CreationTimestamp: started,
				Labels:            map[string]string{common.LabelKeyControllerInstanceID: countBudgetInstanceID, "team": team},
			},
			Status: v1alpha1.WorkflowStatus{Phase: v1alpha1.WorkflowSucceeded, StartedAt: started},
		})
	}
	archive := newCountBudgetArchive(archived)
	server := f.server(archive, f.lister, nil)
	request := listPageRequest(2, "5")
	request.ListOptions.FieldSelector = "ext.showRemainingItemCount=true"
	request.ListOptions.LabelSelector = "team=core"

	page, err := server.ListWorkflows(f.ctx, request)
	require.NoError(t, err)
	require.Len(t, page.Items, 2)
	assert.Equal(t, "archived-0", page.Items[0].Name)
	assert.Equal(t, "archived-1", page.Items[1].Name)
	require.NotNil(t, page.RemainingItemCount)
	// Five live workflows plus the four archived ones the selector matches, less the five skipped
	// and the two on the page.
	assert.Equal(t, int64(2), *page.RemainingItemCount)
	assert.Equal(t, "7", page.Continue)
	assert.Equal(t, 1, f.lister.counts)
	assert.Equal(t, 1, archive.counts)
	countRequest := archive.lastCountRequest(t)
	assert.Zero(t, countRequest.Limit, "a requested total must not carry the page's limit")
	assert.Zero(t, countRequest.Offset, "a requested total must not carry the page's offset")
}

// TestListWorkflowsBoundaryContinuationRespectsSelectors checks the archive probe a page makes when
// the live rows fill it exactly: the probe is scoped by the request's label selector, so an
// archived workflow the selector rejects does not invent a continuation.
func TestListWorkflowsBoundaryContinuationRespectsSelectors(t *testing.T) {
	for name, tc := range map[string]struct {
		archiveTeam  string
		wantContinue string
	}{
		"archived workflow does not match": {"other", ""},
		"archived workflow matches":        {"core", "2"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newCountBudgetFixture(t, 2)
			f.labelLive(t, "team", "core")
			archived := countBudgetArchivedRows()
			for i := range archived {
				archived[i].Labels["team"] = tc.archiveTeam
			}
			archive := newCountBudgetArchive(archived)
			server := f.server(archive, f.lister, nil)
			request := listPageRequest(2, "")
			request.ListOptions.LabelSelector = "team=core"

			page, err := server.ListWorkflows(f.ctx, request)
			require.NoError(t, err)
			require.Len(t, page.Items, 2)
			assert.Equal(t, tc.wantContinue, page.Continue)
			assert.Zero(t, f.lister.counts, "a full live page is not counted")
			assert.Zero(t, archive.lists, "the probe returns no rows")
			assert.Equal(t, 1, archive.haveMores())
		})
	}
}

// TestListWorkflowsUncountedPageAtWatchHub checks the production read: the hub pairs the page with
// the version it was read at, the live rows are projected for a supported mask, and the page costs
// no count. An empty page still carries the hub's version, and only an offset past every live
// workflow is counted to reach the archive.
func TestListWorkflowsUncountedPageAtWatchHub(t *testing.T) {
	f := newCountBudgetFixture(t, 5)
	archive := newCountBudgetArchive(nil)
	hub := newWorkflowWatchHub(f.ctx, f.store, f.lister, f.store, f.instanceIDService)
	const version = "count-budget-version-1"
	objects := make([]any, 0, len(f.workflows))
	for _, wf := range f.workflows {
		objects = append(objects, wf)
	}
	require.NoError(t, hub.Replace(objects, version))
	server := f.server(archive, hub, nil)
	request := func(limit int64, continueToken, selector string) *workflowpkg.WorkflowListRequest {
		r := listPageRequest(limit, continueToken)
		r.Fields = "metadata,items.metadata.name,items.status.phase"
		r.ListOptions.LabelSelector = selector
		return r
	}

	page, err := server.ListWorkflows(f.ctx, request(2, "", ""))
	require.NoError(t, err)
	require.Len(t, page.Items, 2)
	assert.Equal(t, "run-00", page.Items[0].Name)
	assert.Equal(t, "run-01", page.Items[1].Name)
	assert.Equal(t, "2", page.Continue)
	assert.Equal(t, version, page.ResourceVersion)
	assert.Equal(t, 1, f.lister.projections, "the live rows are read from the compact projection")
	assert.Zero(t, f.lister.counts)
	assert.Zero(t, archive.counts+archive.lists+archive.haveMores())

	// A page that matches nothing still carries the version it was read at.
	empty, err := server.ListWorkflows(f.ctx, request(2, "", "team=missing"))
	require.NoError(t, err)
	assert.Empty(t, empty.Items)
	assert.Empty(t, empty.Continue)
	assert.Equal(t, version, empty.ResourceVersion)
	assert.Zero(t, f.lister.counts)
	assert.Equal(t, 1, archive.lists, "an empty page still asks the archive whether it holds the rest of the page")

	// A page that ends exactly at the last live workflow is full from the live rows and is neither
	// counted nor sent to the archive.
	tail, err := server.ListWorkflows(f.ctx, request(2, "3", ""))
	require.NoError(t, err)
	require.Len(t, tail.Items, 2)
	assert.Equal(t, "run-03", tail.Items[0].Name)
	assert.Equal(t, "run-04", tail.Items[1].Name)
	assert.Empty(t, tail.Continue)
	assert.Zero(t, f.lister.counts)
	assert.Equal(t, 1, archive.lists, "a page full of live rows does not read the archive")

	// A page beyond every live workflow needs the live count to translate its offset.
	beyond, err := server.ListWorkflows(f.ctx, request(2, "9", ""))
	require.NoError(t, err)
	assert.Empty(t, beyond.Items)
	assert.Equal(t, version, beyond.ResourceVersion)
	assert.Equal(t, 1, f.lister.counts)
	require.Equal(t, 2, archive.lists)
	assert.Equal(t, 4, archive.lastRequest(t).Offset)
}
