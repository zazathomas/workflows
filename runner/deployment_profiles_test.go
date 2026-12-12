package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/api/resource"
	"sigs.k8s.io/yaml"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
)

const deploymentProfilesRoot = "../deploy"

// deploymentProfile is the expected shape of one profile. The tables in
// docs/runner-profiles.md describe the same values for operators.
type deploymentProfile struct {
	name                     string
	requireDigest            bool
	allowEgress              bool
	runtime                  string
	maxCPUMillis             int64
	maxMemoryMB              int64
	defaultCPUMillis         int64
	defaultMemoryMB          int64
	workspaceMB              int64
	allowUnenforcedWorkspace bool
	brokerConcurrency        int
	brokerMaxQueued          int
	brokerRetentionHours     int
	brokerNetworkPolicy      bool
	brokerResourceQuota      bool
}

var deploymentProfiles = []deploymentProfile{
	{
		name:                     "evaluation",
		requireDigest:            false,
		allowEgress:              true,
		runtime:                  "",
		maxCPUMillis:             4000,
		maxMemoryMB:              8192,
		defaultCPUMillis:         1000,
		defaultMemoryMB:          2048,
		workspaceMB:              4096,
		allowUnenforcedWorkspace: true,
		brokerConcurrency:        2,
		brokerMaxQueued:          256,
		brokerRetentionHours:     24,
		brokerNetworkPolicy:      false,
		brokerResourceQuota:      false,
	},
	{
		name:                     "standard",
		requireDigest:            true,
		allowEgress:              true,
		runtime:                  "",
		maxCPUMillis:             4000,
		maxMemoryMB:              8192,
		defaultCPUMillis:         1000,
		defaultMemoryMB:          2048,
		workspaceMB:              4096,
		allowUnenforcedWorkspace: false,
		brokerConcurrency:        8,
		brokerMaxQueued:          2048,
		brokerRetentionHours:     720,
		brokerNetworkPolicy:      true,
		brokerResourceQuota:      true,
	},
	{
		name:                     "restricted",
		requireDigest:            true,
		allowEgress:              false,
		runtime:                  "runsc",
		maxCPUMillis:             2000,
		maxMemoryMB:              4096,
		defaultCPUMillis:         500,
		defaultMemoryMB:          1024,
		workspaceMB:              1024,
		allowUnenforcedWorkspace: false,
		brokerConcurrency:        4,
		brokerMaxQueued:          1024,
		brokerRetentionHours:     720,
		brokerNetworkPolicy:      true,
		brokerResourceQuota:      true,
	},
}

type profileMetadata struct {
	Name        string            `json:"name"`
	Namespace   string            `json:"namespace"`
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
}

type profileEnvVar struct {
	Name      string `json:"name"`
	Value     string `json:"value"`
	ValueFrom *struct {
		SecretKeyRef *struct {
			Name string `json:"name"`
			Key  string `json:"key"`
		} `json:"secretKeyRef"`
	} `json:"valueFrom"`
}

type profileContainerPort struct {
	Name          string `json:"name"`
	ContainerPort int    `json:"containerPort"`
}

type profileProbe struct {
	TCPSocket *struct {
		Port any `json:"port"`
	} `json:"tcpSocket"`
	HTTPGet *struct {
		Path string `json:"path"`
		Port any    `json:"port"`
	} `json:"httpGet"`
}

type profileSecurityContext struct {
	RunAsUser                *int64 `json:"runAsUser"`
	RunAsGroup               *int64 `json:"runAsGroup"`
	RunAsNonRoot             *bool  `json:"runAsNonRoot"`
	AllowPrivilegeEscalation *bool  `json:"allowPrivilegeEscalation"`
	ReadOnlyRootFilesystem   *bool  `json:"readOnlyRootFilesystem"`
	Privileged               *bool  `json:"privileged"`
	Capabilities             *struct {
		Drop []string `json:"drop"`
	} `json:"capabilities"`
	SeccompProfile *struct {
		Type string `json:"type"`
	} `json:"seccompProfile"`
}

type profileResources struct {
	Requests map[string]string `json:"requests"`
	Limits   map[string]string `json:"limits"`
}

type profileVolumeMount struct {
	Name      string `json:"name"`
	MountPath string `json:"mountPath"`
	ReadOnly  bool   `json:"readOnly"`
	SubPath   string `json:"subPath"`
}

type profileVolume struct {
	Name   string `json:"name"`
	Secret *struct {
		SecretName string `json:"secretName"`
	} `json:"secret"`
}

type profileContainer struct {
	Name            string                 `json:"name"`
	Image           string                 `json:"image"`
	Args            []string               `json:"args"`
	Ports           []profileContainerPort `json:"ports"`
	Env             []profileEnvVar        `json:"env"`
	ReadinessProbe  *profileProbe          `json:"readinessProbe"`
	LivenessProbe   *profileProbe          `json:"livenessProbe"`
	SecurityContext profileSecurityContext `json:"securityContext"`
	Resources       profileResources       `json:"resources"`
	VolumeMounts    []profileVolumeMount   `json:"volumeMounts"`
}

type profileDeployment struct {
	Metadata profileMetadata `json:"metadata"`
	Spec     struct {
		Replicas *int `json:"replicas"`
		Template struct {
			Metadata profileMetadata `json:"metadata"`
			Spec     struct {
				AutomountServiceAccountToken *bool                   `json:"automountServiceAccountToken"`
				SecurityContext              *profileSecurityContext `json:"securityContext"`
				Containers                   []profileContainer      `json:"containers"`
				Volumes                      []profileVolume         `json:"volumes"`
			} `json:"spec"`
		} `json:"template"`
	} `json:"spec"`
}

type profileService struct {
	Metadata profileMetadata `json:"metadata"`
	Spec     struct {
		Type     string            `json:"type"`
		Selector map[string]string `json:"selector"`
		Ports    []struct {
			Name       string `json:"name"`
			Port       int    `json:"port"`
			TargetPort any    `json:"targetPort"`
		} `json:"ports"`
	} `json:"spec"`
}

type profileNetworkPolicy struct {
	Metadata profileMetadata `json:"metadata"`
	Spec     struct {
		PodSelector *struct {
			MatchLabels map[string]string `json:"matchLabels"`
		} `json:"podSelector"`
		PolicyTypes []string             `json:"policyTypes"`
		Ingress     []profileNetworkRule `json:"ingress"`
		Egress      []profileNetworkRule `json:"egress"`
	} `json:"spec"`
}

type profileNetworkRule struct {
	From  []profileNetworkPeer `json:"from"`
	To    []profileNetworkPeer `json:"to"`
	Ports []struct {
		Protocol string `json:"protocol"`
		Port     any    `json:"port"`
	} `json:"ports"`
}

type profileNetworkPeer struct {
	NamespaceSelector *struct {
		MatchLabels map[string]string `json:"matchLabels"`
	} `json:"namespaceSelector"`
}

type profileResourceQuota struct {
	Metadata profileMetadata `json:"metadata"`
	Spec     struct {
		Hard map[string]string `json:"hard"`
	} `json:"spec"`
}

func profileManifestDocs(t *testing.T, path string) map[string][]string {
	t.Helper()
	contents, err := os.ReadFile(path)
	require.NoError(t, err, "read %s", path)
	docs := map[string][]string{}
	for i, raw := range strings.Split(string(contents), "\n---") {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		var envelope struct {
			APIVersion string `json:"apiVersion"`
			Kind       string `json:"kind"`
		}
		require.NoError(t, yaml.Unmarshal([]byte(raw), &envelope), "%s document %d", path, i)
		require.NotEmpty(t, envelope.APIVersion, "%s document %d has no apiVersion", path, i)
		require.NotEmpty(t, envelope.Kind, "%s document %d has no kind", path, i)
		docs[envelope.Kind] = append(docs[envelope.Kind], raw)
	}
	return docs
}

func decodeProfileDoc[T any](t *testing.T, raw string) T {
	t.Helper()
	var value T
	require.NoError(t, yaml.Unmarshal([]byte(raw), &value))
	return value
}

func profileEnvMap(container profileContainer) map[string]profileEnvVar {
	env := make(map[string]profileEnvVar, len(container.Env))
	for _, variable := range container.Env {
		env[variable.Name] = variable
	}
	return env
}

func profileQuantities(t *testing.T, values map[string]string) map[string]resource.Quantity {
	t.Helper()
	quantities := make(map[string]resource.Quantity, len(values))
	for name, raw := range values {
		quantity, err := resource.ParseQuantity(raw)
		require.NoError(t, err, "parse quantity %s=%q", name, raw)
		quantities[name] = quantity
	}
	return quantities
}

func profilePortString(port any) string {
	return fmt.Sprint(port)
}

func TestDeploymentProfileRunnerPolicies(t *testing.T) {
	for _, profile := range deploymentProfiles {
		t.Run(profile.name, func(t *testing.T) {
			policy, err := LoadPolicy(filepath.Join(deploymentProfilesRoot, "runners", "profiles", profile.name, "policy.json"))
			require.NoError(t, err)

			assert.False(t, policy.AllowRoot, "every profile runs jobs as an unprivileged user")
			assert.Equal(t, profile.requireDigest, policy.RequireDigest)
			assert.Equal(t, profile.allowEgress, policy.AllowEgress)
			assert.Equal(t, profile.runtime, policy.Runtime)
			assert.Equal(t, profile.maxCPUMillis, policy.MaxCPUMillis)
			assert.Equal(t, profile.maxMemoryMB, policy.MaxMemoryMB)
			assert.Equal(t, profile.workspaceMB, policy.workspaceMB())
			assert.Equal(t, profile.allowUnenforcedWorkspace, policy.AllowUnenforcedWorkspaceQuota)
			assert.Empty(t, policy.ReadOnlyMounts, "the shipped profiles add no host mounts")
			assert.Empty(t, policy.WritableMounts, "the shipped profiles add no writable host mounts")
			assert.Empty(t, policy.Credentials, "the shipped profiles allow no broker credentials")
			assert.Empty(t, policy.JobSigners, "an operator pins signer keys before using signatures")
			assert.Empty(t, policy.CosignKeys, "an operator installs the public key before enabling cosign")

			// Defaults stay below the ceilings, and a request above the ceiling
			// is clamped for the container and rejected before it is created.
			cpu, memory := policy.jobResources(&api.JobSpec{})
			assert.Equal(t, profile.defaultCPUMillis, cpu)
			assert.Equal(t, profile.defaultMemoryMB, memory)
			cpu, memory = policy.jobResources(&api.JobSpec{Task: api.JobTemplate{Resources: &api.Resources{
				CPUMillis: profile.maxCPUMillis * 2,
				MemoryMB:  profile.maxMemoryMB * 2,
			}}})
			assert.Equal(t, profile.maxCPUMillis, cpu)
			assert.Equal(t, profile.maxMemoryMB, memory)

			registry := policy.AllowedRegistries[0]
			digestJob := func() *api.JobSpec {
				job := testJob()
				job.Task.Image = registry + "/team/tool@sha256:a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2"
				return job
			}
			require.NoError(t, policy.CheckJob(digestJob()), "a digest-pinned image from an allowed registry passes")

			tagged := digestJob()
			tagged.Task.Image = registry + "/team/tool:latest"
			if policy.RequireDigest {
				require.ErrorContains(t, policy.CheckJob(tagged), "digest-pinned")
			} else {
				require.NoError(t, policy.CheckJob(tagged), "the evaluation profile permits tags")
			}

			foreign := digestJob()
			foreign.Task.Image = "example.com/team/tool@sha256:a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2"
			require.ErrorContains(t, policy.CheckJob(foreign), "not in the runner allow-list")

			over := digestJob()
			over.Task.Resources = &api.Resources{CPUMillis: profile.maxCPUMillis + 1}
			require.ErrorContains(t, policy.CheckJob(over), "runner ceiling")
		})
	}
}

func TestDeploymentProfileBrokerManifests(t *testing.T) {
	for _, profile := range deploymentProfiles {
		t.Run(profile.name, func(t *testing.T) {
			path := filepath.Join(deploymentProfilesRoot, "runner-broker", "profiles", profile.name, "broker.yaml")
			docs := profileManifestDocs(t, path)

			require.Len(t, docs["Deployment"], 1)
			deployment := decodeProfileDoc[profileDeployment](t, docs["Deployment"][0])
			assert.Equal(t, "runner-broker", deployment.Metadata.Name)
			assert.Equal(t, "runner-system", deployment.Metadata.Namespace)
			assert.Equal(t, profile.name, deployment.Metadata.Annotations["runner-profiles.argoproj.io/profile"])
			assert.Equal(t, "provisional", deployment.Metadata.Annotations["runner-profiles.argoproj.io/ha"],
				"multi-replica support is provisional until the Phase 4 recovery tests pass")
			require.NotNil(t, deployment.Spec.Replicas)
			assert.Equal(t, 1, *deployment.Spec.Replicas, "every shipped profile keeps one broker replica")

			pod := deployment.Spec.Template.Spec
			require.NotNil(t, pod.AutomountServiceAccountToken)
			assert.False(t, *pod.AutomountServiceAccountToken)
			require.NotNil(t, pod.SecurityContext)
			require.NotNil(t, pod.SecurityContext.RunAsNonRoot)
			assert.True(t, *pod.SecurityContext.RunAsNonRoot)
			require.NotNil(t, pod.SecurityContext.SeccompProfile)
			assert.Equal(t, "RuntimeDefault", pod.SecurityContext.SeccompProfile.Type)
			require.Len(t, pod.Containers, 1)
			container := pod.Containers[0]
			assert.Equal(t, "broker", container.Name)
			assert.Contains(t, container.Image, "runner-broker")
			assert.NotContains(t, container.Image, ":latest", "pin the broker image by digest")
			assert.Equal(t, []string{"serve"}, container.Args)
			assert.Equal(t, "runner-broker", deployment.Spec.Template.Metadata.Labels["app"],
				"the pod labels are the selector the Service and NetworkPolicy use")

			containerSecurity := container.SecurityContext
			require.NotNil(t, containerSecurity.RunAsNonRoot)
			assert.True(t, *containerSecurity.RunAsNonRoot)
			require.NotNil(t, containerSecurity.RunAsUser)
			assert.NotZero(t, *containerSecurity.RunAsUser)
			require.NotNil(t, containerSecurity.AllowPrivilegeEscalation)
			assert.False(t, *containerSecurity.AllowPrivilegeEscalation)
			require.NotNil(t, containerSecurity.ReadOnlyRootFilesystem)
			assert.True(t, *containerSecurity.ReadOnlyRootFilesystem)
			assert.Nil(t, containerSecurity.Privileged, "the broker never needs a privileged container")
			require.NotNil(t, containerSecurity.Capabilities)
			assert.Contains(t, containerSecurity.Capabilities.Drop, "ALL")
			require.NotNil(t, containerSecurity.SeccompProfile)
			assert.Equal(t, "RuntimeDefault", containerSecurity.SeccompProfile.Type)

			require.NotEmpty(t, container.Ports)
			ports := map[string]int{}
			for _, port := range container.Ports {
				ports[port.Name] = port.ContainerPort
			}
			assert.Equal(t, 8443, ports["https"])

			require.NotNil(t, container.ReadinessProbe)
			require.NotNil(t, container.ReadinessProbe.TCPSocket)
			assert.Equal(t, "https", profilePortString(container.ReadinessProbe.TCPSocket.Port))
			require.NotNil(t, container.LivenessProbe)
			require.NotNil(t, container.LivenessProbe.TCPSocket)
			assert.Nil(t, container.LivenessProbe.HTTPGet,
				"liveness checks the listener, so a database or credential-provider outage does not restart the broker")
			assert.Equal(t, "https", profilePortString(container.LivenessProbe.TCPSocket.Port))

			requests := profileQuantities(t, container.Resources.Requests)
			limits := profileQuantities(t, container.Resources.Limits)
			for _, name := range []string{"cpu", "memory"} {
				require.Contains(t, requests, name)
				require.Contains(t, limits, name)
				limit, request := limits[name], requests[name]
				assert.GreaterOrEqual(t, limit.Cmp(request), 0, "%s limit must not be below its request", name)
			}

			env := profileEnvMap(container)
			for _, name := range []string{
				"BROKER_NAMESPACE", "BROKER_POOL", "BROKER_CONCURRENCY", "BROKER_DB_MAX_OPEN_CONNS",
				"BROKER_MAX_QUEUED", "BROKER_MAX_CLAIM_WAITERS", "BROKER_RETENTION_HOURS",
				"BROKER_INTEREST_SECONDS", "BROKER_DATABASE_URL", "BROKER_PLUGIN_TOKEN_FILE",
				"BROKER_TLS_CERT", "BROKER_TLS_KEY", "BROKER_ADMIN_TOKENS_FILE", "BROKER_CREDENTIAL_KEY_FILE",
			} {
				_, ok := env[name]
				assert.Truef(t, ok, "the broker needs %s", name)
			}
			assert.Equal(t, "builds", env["BROKER_NAMESPACE"].Value)
			assert.Equal(t, "build", env["BROKER_POOL"].Value)

			concurrency, err := strconv.Atoi(env["BROKER_CONCURRENCY"].Value)
			require.NoError(t, err)
			assert.Equal(t, profile.brokerConcurrency, concurrency)
			maxQueued, err := strconv.Atoi(env["BROKER_MAX_QUEUED"].Value)
			require.NoError(t, err)
			assert.Equal(t, profile.brokerMaxQueued, maxQueued)
			retention, err := strconv.Atoi(env["BROKER_RETENTION_HOURS"].Value)
			require.NoError(t, err)
			assert.Equal(t, profile.brokerRetentionHours, retention)

			databaseURL := env["BROKER_DATABASE_URL"]
			require.NotNil(t, databaseURL.ValueFrom)
			require.NotNil(t, databaseURL.ValueFrom.SecretKeyRef)
			assert.Equal(t, "runner-broker-database", databaseURL.ValueFrom.SecretKeyRef.Name)
			assert.Equal(t, "url", databaseURL.ValueFrom.SecretKeyRef.Key)

			mounts := map[string]profileVolumeMount{}
			for _, mount := range container.VolumeMounts {
				mounts[mount.Name] = mount
				assert.True(t, mount.ReadOnly, "secret mount %s is read-only", mount.Name)
			}
			secretVolumes := map[string]string{}
			for _, volume := range pod.Volumes {
				require.NotNil(t, volume.Secret, "profile volume %s must come from a Secret", volume.Name)
				secretVolumes[volume.Name] = volume.Secret.SecretName
			}
			for volume, secret := range map[string]string{
				"broker-tls":            "runner-broker-tls",
				"broker-admin":          "runner-broker-admin",
				"broker-token":          "runner-broker-plugin",
				"broker-credential-key": "runner-broker-credential-key",
			} {
				assert.Equal(t, secret, secretVolumes[volume])
				assert.Contains(t, mounts, volume)
			}
			assert.Equal(t, mounts["broker-tls"].MountPath+"/tls.crt", env["BROKER_TLS_CERT"].Value)
			assert.Equal(t, mounts["broker-tls"].MountPath+"/tls.key", env["BROKER_TLS_KEY"].Value)
			assert.Equal(t, mounts["broker-token"].MountPath+"/token", env["BROKER_PLUGIN_TOKEN_FILE"].Value)
			assert.Equal(t, mounts["broker-admin"].MountPath+"/tokens.json", env["BROKER_ADMIN_TOKENS_FILE"].Value)
			assert.Equal(t, mounts["broker-credential-key"].MountPath+"/key", env["BROKER_CREDENTIAL_KEY_FILE"].Value)

			require.Len(t, docs["Service"], 1)
			service := decodeProfileDoc[profileService](t, docs["Service"][0])
			assert.Equal(t, "runner-broker", service.Metadata.Name)
			assert.Equal(t, "runner-system", service.Metadata.Namespace)
			assert.Equal(t, "ClusterIP", service.Spec.Type)
			assert.Equal(t, map[string]string{"app": "runner-broker"}, service.Spec.Selector)
			require.Len(t, service.Spec.Ports, 1)
			assert.Equal(t, "https", service.Spec.Ports[0].Name)
			assert.Equal(t, 8443, service.Spec.Ports[0].Port)
			assert.Equal(t, "https", profilePortString(service.Spec.Ports[0].TargetPort))

			if profile.brokerNetworkPolicy {
				require.Len(t, docs["NetworkPolicy"], 1)
				policy := decodeProfileDoc[profileNetworkPolicy](t, docs["NetworkPolicy"][0])
				require.NotNil(t, policy.Spec.PodSelector)
				assert.Equal(t, map[string]string{"app": "runner-broker"}, policy.Spec.PodSelector.MatchLabels)
				assert.ElementsMatch(t, []string{"Ingress", "Egress"}, policy.Spec.PolicyTypes)

				ingressNamespaces := map[string]bool{}
				for _, rule := range policy.Spec.Ingress {
					for _, peer := range rule.From {
						require.NotNil(t, peer.NamespaceSelector)
						ingressNamespaces[peer.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"]] = true
					}
					for _, port := range rule.Ports {
						assert.Equal(t, "8443", profilePortString(port.Port))
					}
				}
				assert.True(t, ingressNamespaces["builds"], "the plugin namespace may reach the broker")
				assert.True(t, ingressNamespaces["ingress-nginx"], "the ingress controller may reach the broker")

				egressPorts := map[string]bool{}
				for _, rule := range policy.Spec.Egress {
					for _, peer := range rule.To {
						require.NotNil(t, peer.NamespaceSelector)
					}
					for _, port := range rule.Ports {
						egressPorts[profilePortString(port.Port)] = true
					}
				}
				assert.True(t, egressPorts["5432"], "the broker reaches its database")
				assert.True(t, egressPorts["53"], "the broker resolves the database hostname")
			} else {
				assert.Empty(t, docs["NetworkPolicy"], "the evaluation profile leaves network policy to the disposable cluster")
			}

			if profile.brokerResourceQuota {
				require.Len(t, docs["ResourceQuota"], 1)
				quota := decodeProfileDoc[profileResourceQuota](t, docs["ResourceQuota"][0])
				hard := profileQuantities(t, quota.Spec.Hard)
				pods, ok := hard["pods"]
				require.True(t, ok)
				assert.GreaterOrEqual(t, pods.Value(), int64(2), "the quota leaves room for one rolling update")

				quotaCPU := profileQuantities(t, map[string]string{"cpu": quota.Spec.Hard["limits.cpu"]})["cpu"]
				quotaMemory := profileQuantities(t, map[string]string{"memory": quota.Spec.Hard["limits.memory"]})["memory"]
				assert.GreaterOrEqual(t, quotaCPU.Cmp(limits["cpu"]), 0)
				assert.GreaterOrEqual(t, quotaMemory.Cmp(limits["memory"]), 0)
			} else {
				assert.Empty(t, docs["ResourceQuota"], "the evaluation profile carries no namespace quota")
			}
		})
	}
}

func TestDeploymentProfilesGetStricter(t *testing.T) {
	evaluation, standard, restricted := deploymentProfiles[0], deploymentProfiles[1], deploymentProfiles[2]
	assert.True(t, evaluation.allowEgress && standard.allowEgress)
	assert.False(t, restricted.allowEgress)
	assert.NotEmpty(t, restricted.runtime)
	assert.LessOrEqual(t, restricted.maxCPUMillis, standard.maxCPUMillis)
	assert.LessOrEqual(t, restricted.maxMemoryMB, standard.maxMemoryMB)
	assert.LessOrEqual(t, restricted.brokerConcurrency, standard.brokerConcurrency)
	assert.LessOrEqual(t, restricted.brokerMaxQueued, standard.brokerMaxQueued)
}
