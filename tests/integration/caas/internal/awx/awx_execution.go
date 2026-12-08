// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package awx

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strconv"

	"github.com/osac-project/osac/osac-operator/pkg/aap"

	"github.com/osac-project/osac/tests/integration/caas/internal/harness"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"
)

// AWXExecutionEvidence records the container image seen in a real AWX worker Pod.
// JobID and SCMRevision identify the automation execution.
//
// ImageReference is the image requested by the Pod. ImageID is the image ID
// reported by the container runtime, providing evidence of what actually ran.
// PodName, PodUID and NodeName locate that execution even after AWX deletes its Pod.
type AWXExecutionEvidence struct {
	JobID          string `json:"job"`
	PodName        string `json:"pod"`
	PodUID         string `json:"uid"`
	NodeName       string `json:"node"`
	ImageReference string `json:"image"`
	ImageID        string `json:"imageID"`
	SCMRevision    string `json:"revision,omitempty"`
}

// Installation contains verified AWX deployment inputs and separate profile
// expectations used by the integration suite.
//
// The saved AWX project, execution environment and instance group IDs let each
// job check confirm that it used the verified configuration.
type Installation struct {
	Client                    *aap.Client       `json:"-"`
	ProjectURL                string            `json:"projectURL"`
	ProjectCommit             string            `json:"projectCommit"`
	EEImage                   string            `json:"eeImage"`
	EEPullPolicy              corev1.PullPolicy `json:"eePullPolicy"`
	NetworkingEnabled         bool              `json:"-"`
	ExpectedNetworkingEnabled *bool             `json:"-"`
	ProfileName               string            `json:"-"`
	Services                  string            `json:"-"`
	ExpectedFabric            string            `json:"-"`
	ExpectedK8s               string            `json:"-"`

	projectID              int
	executionEnvironmentID int
	instanceGroupIDs       map[string]int
}

// Open connects to AWX and verifies the selected project, execution image and required groups.
// Profile expectations come from the test runner, separate from the Helm values.
func Open(ctx context.Context, e *harness.Environment) (*Installation, error) {
	secret, err := e.Kube.CoreV1().Secrets(e.Namespace).Get(ctx, "awx-token", metav1.GetOptions{})
	if err != nil {
		return nil, err
	}

	api := aap.NewClient("http://awx.awx.localhost:8080/api", string(secret.Data["token"]), false)

	profile, err := profileSettingsFromEnvironment()
	if err != nil {
		return nil, err
	}

	return checkConfiguration(ctx, e, api, profile)
}

// profileSettings contains the test expectations passed by the profile runner.
type profileSettings struct {
	name                      string
	services                  string
	fabricManager             string
	k8sManager                string
	expectedNetworkingEnabled *bool
}

// profileSettingsFromEnvironment reads test-only profile expectations.
func profileSettingsFromEnvironment() (profileSettings, error) {
	profile := profileSettings{
		name:          os.Getenv("NETWORK_PROFILE_NAME"),
		services:      os.Getenv("NETWORK_PROFILE_SERVICES"),
		fabricManager: os.Getenv("EXPECTED_FABRIC_MANAGER"),
		k8sManager:    os.Getenv("EXPECTED_K8S_MANAGER"),
	}
	if profile.name == "" {
		profile.name = "custom"
	}

	if value := os.Getenv("EXPECTED_NETWORKING_ENABLED"); value != "" {
		enabled, err := parseNetworkingEnabled(value)
		if err != nil {
			return profileSettings{}, err
		}

		profile.expectedNetworkingEnabled = &enabled
	}

	return profile, nil
}

// checkConfiguration verifies deployment inputs independently of observed jobs.
func checkConfiguration(
	ctx context.Context,
	e *harness.Environment,
	api *aap.Client,
	profile profileSettings,
) (*Installation, error) {
	if profile.name == "" {
		profile.name = "custom"
	}

	configuration, err := e.Kube.CoreV1().ConfigMaps(e.Namespace).Get(ctx, "caas-it-configuration", metav1.GetOptions{})
	if err != nil {
		return nil, err
	}

	selected := &Installation{
		Client:                    api,
		ProjectURL:                configuration.Data["projectURL"],
		ProjectCommit:             configuration.Data["projectCommit"],
		EEImage:                   configuration.Data["eeImage"],
		EEPullPolicy:              corev1.PullPolicy(configuration.Data["eePullPolicy"]),
		ProfileName:               profile.name,
		Services:                  profile.services,
		ExpectedFabric:            profile.fabricManager,
		ExpectedK8s:               profile.k8sManager,
		ExpectedNetworkingEnabled: profile.expectedNetworkingEnabled,
		instanceGroupIDs:          map[string]int{},
	}

	if selected.ProjectURL == "" || len(selected.ProjectCommit) != 40 || selected.EEImage == "" {
		return nil, fmt.Errorf("AWX Git URL, commit and EE image must be configured")
	}

	pull, ok := map[corev1.PullPolicy]string{
		corev1.PullAlways:       "always",
		corev1.PullIfNotPresent: "missing",
		corev1.PullNever:        "never",
	}[selected.EEPullPolicy]
	if !ok {
		return nil, fmt.Errorf("invalid EE pull policy %q", selected.EEPullPolicy)
	}

	projects, err := api.ListProjects(ctx, "osac")
	if err != nil {
		return nil, err
	}

	if len(projects) != 1 {
		return nil, fmt.Errorf("expected one OSAC AWX project")
	}

	project := projects[0]
	if project.SCMType != "git" || project.SCMURL != selected.ProjectURL || project.SCMBranch != selected.ProjectCommit ||
		project.SCMRevision != selected.ProjectCommit ||
		project.Status != "successful" {
		return nil, fmt.Errorf("AWX project has not synced the selected Git URL/commit")
	}

	selected.projectID = project.ID

	environments, err := api.ListExecutionEnvironments(ctx, "osac-ee")
	if err != nil {
		return nil, err
	}

	if len(environments) != 1 || environments[0].Image != selected.EEImage || environments[0].Pull != pull {
		return nil, fmt.Errorf("AWX execution environment differs from the selected image/pull policy")
	}

	selected.executionEnvironmentID = environments[0].ID
	if err := selected.checkInstanceGroups(ctx); err != nil {
		return nil, err
	}

	slog.InfoContext(ctx, "verified AWX deployment inputs",
		"projectID", selected.projectID,
		"revision", selected.ProjectCommit,
		"executionEnvironmentID", selected.executionEnvironmentID,
		"groups", len(selected.instanceGroupIDs),
	)

	return selected, nil
}

// parseNetworkingEnabled reads the optional provisioning expectation from the profile runner.
func parseNetworkingEnabled(value string) (bool, error) {
	enabled, err := strconv.ParseBool(value)
	if err != nil {
		return false, fmt.Errorf("invalid profile networking-enabled expectation")
	}

	return enabled, nil
}

// checkInstanceGroups observes the production groups required by this suite.
func (selected *Installation) checkInstanceGroups(ctx context.Context) error {
	requiredGroups := []string{
		"osac-bare-metal-fulfillment-ig",
		"osac-cluster-fulfillment-ig",
		"osac-networking-operations-ig",
	}

	for _, name := range requiredGroups {
		groups, err := selected.Client.ListInstanceGroups(ctx, name)
		if err != nil {
			return err
		}

		if len(groups) != 1 || !groups[0].IsContainerGroup {
			return fmt.Errorf("missing production container group %s", name)
		}

		var pod corev1.Pod

		if err := yaml.Unmarshal([]byte(groups[0].PodSpecOverride), &pod); err != nil {
			return err
		}

		worker := false

		for _, container := range pod.Spec.Containers {
			if container.Name == "worker" {
				worker = true
			}
		}

		if !worker || pod.Spec.ServiceAccountName != "osac-sa" {
			return fmt.Errorf("%s differs from the required worker layout or service account", name)
		}

		if name == "osac-networking-operations-ig" && !networkingSettingsMounted(pod) {
			return fmt.Errorf("%s does not load the production network settings and credentials", name)
		}

		selected.instanceGroupIDs[name] = groups[0].ID
		slog.DebugContext(ctx, "verified AWX production container group", "group", name, "id", groups[0].ID)
	}

	return nil
}

// networkingSettingsMounted confirms networking jobs receive the production manager settings.
func networkingSettingsMounted(pod corev1.Pod) bool {
	for _, container := range pod.Spec.Containers {
		if container.Name != "worker" {
			continue
		}

		configMapMounted, secretMounted := false, false
		for _, source := range container.EnvFrom {
			configMapMounted = configMapMounted ||
				(source.ConfigMapRef != nil && source.ConfigMapRef.Name == "network-fulfillment-ig" && source.Prefix == "")
			secretMounted = secretMounted ||
				(source.SecretRef != nil && source.SecretRef.Name == "network-fulfillment-ig" && source.Prefix == "")
		}

		return configMapMounted && secretMounted
	}

	return false
}

// CheckExecution checks a job's submitted resource, playbook, Git
// revision, execution environment and instance group against the configuration
// verified at startup. It also checks the saved worker Pod and
// returns the image information reported by the container runtime.
//
// The caller supplies its observed job after validating the installation and
// starting Pod observation. Job outcomes are checked separately, including
// failures that occurred before a Pod started.
func (selected *Installation) CheckExecution(
	job aap.Job,
	resource metav1.Object,
	playbook string,
	jobPods *JobPodObserver,
) (*AWXExecutionEvidence, error) {
	groupID, err := selected.executionGroupID(playbook)
	if err != nil {
		return nil, err
	}

	if err := selected.checkExecutionJob(job, resource, playbook, groupID); err != nil {
		return nil, err
	}

	if playbook == "osac-aap/playbook_osac_network_task.yml" {
		if err := selected.checkNetworkManager(job); err != nil {
			return nil, err
		}
	}

	return selected.executionEvidence(job, resource, jobPods)
}

// checkExecutionJob confirms the observed job belongs to the selected resource and inputs.
func (selected *Installation) checkExecutionJob(
	job aap.Job,
	resource metav1.Object,
	playbook string,
	groupID int,
) error {
	scope, err := parseJobResourceScope(job)
	if err != nil {
		return err
	}

	if scope.Metadata.UID != resource.GetUID() || scope.Metadata.Namespace != resource.GetNamespace() ||
		!tenantMatchesJob(scope, resource.GetAnnotations()[harness.TenantAnnotation]) {
		return fmt.Errorf("job submitted another resource incarnation or scope")
	}

	if job.Playbook != playbook || job.ProjectID != selected.projectID || job.SCMRevision != selected.ProjectCommit ||
		job.ExecutionEnvironmentID != selected.executionEnvironmentID || job.InstanceGroupID != groupID {
		return fmt.Errorf("job differs from the selected playbook, Git revision, EE or execution group")
	}

	return nil
}

// executionEvidence checks the worker Pod and returns its observed runtime image identity.
func (selected *Installation) executionEvidence(
	job aap.Job,
	resource metav1.Object,
	jobPods *JobPodObserver,
) (*AWXExecutionEvidence, error) {
	id := strconv.Itoa(job.ID)

	pod, err := jobPods.podForJob(id)
	if err != nil {
		return nil, err
	}

	if pod.Spec.ServiceAccountName != "osac-sa" {
		return nil, fmt.Errorf("execution service account differs from production")
	}

	for _, container := range pod.Spec.Containers {
		if container.Name != "worker" {
			continue
		}

		if container.Image != selected.EEImage || container.ImagePullPolicy != selected.EEPullPolicy {
			return nil, fmt.Errorf("execution Pod requested another EE or pull policy")
		}

		for _, status := range pod.Status.ContainerStatuses {
			if status.Name == "worker" && status.ImageID != "" {
				slog.Debug("verified AWX execution runtime",
					"job", job.ID,
					"resourceUID", resource.GetUID(),
					"namespace", resource.GetNamespace(),
					"pod", pod.Name,
					"podUID", pod.UID,
					"node", pod.Spec.NodeName,
					"revision", job.SCMRevision,
				)

				return &AWXExecutionEvidence{
					JobID:          id,
					PodName:        pod.Name,
					PodUID:         string(pod.UID),
					NodeName:       pod.Spec.NodeName,
					ImageReference: container.Image,
					ImageID:        status.ImageID,
					SCMRevision:    job.SCMRevision,
				}, nil
			}
		}
	}

	return nil, fmt.Errorf("execution runtime image identity is unavailable")
}

// checkNetworkManager verifies the production task received the profile's selected manager.
func (selected *Installation) checkNetworkManager(job aap.Job) error {
	var inputs struct {
		Vars struct {
			Task    string `json:"task"`
			Manager struct {
				Name string `json:"name"`
				Type string `json:"type"`
			} `json:"manager"`
		} `json:"osac_job_vars"`
	}

	if err := json.Unmarshal([]byte(job.ExtraVars), &inputs); err != nil {
		return fmt.Errorf("network job %d has unreadable task and manager inputs", job.ID)
	}

	if inputs.Vars.Task == "" {
		return fmt.Errorf("network job %d has no production task name", job.ID)
	}

	expected, supported := map[string]string{
		"fabric":     selected.ExpectedFabric,
		"kubernetes": selected.ExpectedK8s,
	}[inputs.Vars.Manager.Type]
	if !supported {
		return fmt.Errorf("network job %d has unsupported manager type %q", job.ID, inputs.Vars.Manager.Type)
	}

	if inputs.Vars.Manager.Name == "" {
		return fmt.Errorf("network job %d has no selected %s manager name", job.ID, inputs.Vars.Manager.Type)
	}

	if expected == "" && selected.ProfileName != "custom" {
		return fmt.Errorf("network job %d selected unconfigured %s manager %q for profile %q",
			job.ID, inputs.Vars.Manager.Type, inputs.Vars.Manager.Name, selected.ProfileName)
	}

	if expected != "" && inputs.Vars.Manager.Name != expected {
		return fmt.Errorf("network job %d selected %s manager %q; profile requires %q",
			job.ID, inputs.Vars.Manager.Type, inputs.Vars.Manager.Name, expected)
	}

	return nil
}

// executionGroupID selects the verified production group independently of observed jobs.
func (selected *Installation) executionGroupID(playbook string) (int, error) {
	var name string

	switch playbook {
	case "osac-aap/playbook_osac_create_bare_metal_instance.yml",
		"osac-aap/playbook_osac_delete_bare_metal_instance.yml":
		name = "osac-bare-metal-fulfillment-ig"
	case "osac-aap/playbook_osac_create_hosted_cluster.yml",
		"osac-aap/playbook_osac_delete_hosted_cluster.yml":
		name = "osac-cluster-fulfillment-ig"
	case "osac-aap/playbook_osac_network_task.yml":
		if !selected.NetworkingEnabled {
			return 0, fmt.Errorf("networking execution is disabled")
		}

		name = "osac-networking-operations-ig"
	default:
		return 0, fmt.Errorf("unsupported execution playbook %q", playbook)
	}

	id, ok := selected.instanceGroupIDs[name]
	if !ok {
		return 0, fmt.Errorf("missing verified execution group %s", name)
	}

	return id, nil
}
