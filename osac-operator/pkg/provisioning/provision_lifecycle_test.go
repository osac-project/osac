/*
Copyright 2025.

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

package provisioning

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

// mockProvider implements ProvisioningProvider for unit tests in the provisioning package.
type mockProvider struct {
	triggerProvisionFunc     func(ctx context.Context, resource client.Object) (*ProvisionResult, error)
	getProvisionStatusFunc   func(ctx context.Context, resource client.Object, jobID string) (ProvisionStatus, error)
	triggerDeprovisionFunc   func(ctx context.Context, resource client.Object, provisionJobs []v1alpha1.JobStatus) (*DeprovisionResult, error)
	getDeprovisionStatusFunc func(ctx context.Context, resource client.Object, jobID string) (ProvisionStatus, error)
}

type mockProviderWithExtraVars struct {
	*mockProvider
	triggerProvisionWithExtraVarsFunc   func(ctx context.Context, resource client.Object, extraVars map[string]any) (*ProvisionResult, error)
	getProvisionStatusWithExtraVarsFunc func(ctx context.Context, resource client.Object, jobID string) (ProvisionStatusWithExtraVars, error)
}

func (m *mockProviderWithExtraVars) TriggerProvisionWithExtraVars(ctx context.Context, resource client.Object, extraVars map[string]any) (*ProvisionResult, error) {
	if m.triggerProvisionWithExtraVarsFunc != nil {
		return m.triggerProvisionWithExtraVarsFunc(ctx, resource, extraVars)
	}
	return m.mockProvider.TriggerProvision(ctx, resource)
}

func (m *mockProviderWithExtraVars) GetProvisionStatusWithExtraVars(ctx context.Context, resource client.Object, jobID string) (ProvisionStatusWithExtraVars, error) {
	if m.getProvisionStatusWithExtraVarsFunc != nil {
		return m.getProvisionStatusWithExtraVarsFunc(ctx, resource, jobID)
	}
	status, err := m.mockProvider.GetProvisionStatus(ctx, resource, jobID)
	return ProvisionStatusWithExtraVars{ProvisionStatus: status}, err
}

func (m *mockProvider) TriggerProvision(ctx context.Context, resource client.Object) (*ProvisionResult, error) {
	if m.triggerProvisionFunc != nil {
		return m.triggerProvisionFunc(ctx, resource)
	}
	return &ProvisionResult{JobID: "mock-job", InitialState: v1alpha1.JobStatePending}, nil
}
func (m *mockProvider) GetProvisionStatus(ctx context.Context, resource client.Object, jobID string) (ProvisionStatus, error) {
	if m.getProvisionStatusFunc != nil {
		return m.getProvisionStatusFunc(ctx, resource, jobID)
	}
	return ProvisionStatus{JobID: jobID, State: v1alpha1.JobStateSucceeded}, nil
}
func (m *mockProvider) TriggerDeprovision(ctx context.Context, resource client.Object, provisionJobs []v1alpha1.JobStatus) (*DeprovisionResult, error) {
	return m.triggerDeprovisionFunc(ctx, resource, provisionJobs)
}
func (m *mockProvider) GetDeprovisionStatus(ctx context.Context, resource client.Object, jobID string) (ProvisionStatus, error) {
	return m.getDeprovisionStatusFunc(ctx, resource, jobID)
}
func (m *mockProvider) Name() string { return "mock" }

var ctx = context.Background()

var _ = ginkgo.Describe("EvaluateAction", func() {
	noAPIServerJob := func() bool { return false }
	apiServerHasJob := func() bool { return true }

	ginkgo.DescribeTable("returns the correct action",
		func(jobs []v1alpha1.JobStatus, desiredVersion string, checkAPIServer func() bool, expectedAction Action) {
			state := &State{
				Jobs:                 &jobs,
				DesiredConfigVersion: desiredVersion,
			}
			action, _ := EvaluateAction(state, checkAPIServer)
			Expect(action).To(Equal(expectedAction))
		},

		ginkgo.Entry("no jobs -> trigger",
			[]v1alpha1.JobStatus{},
			"v1",
			noAPIServerJob,
			Trigger,
		),

		ginkgo.Entry("no jobs, API server has job -> requeue",
			[]v1alpha1.JobStatus{},
			"v2",
			apiServerHasJob,
			Requeue,
		),

		ginkgo.Entry("running job -> poll",
			[]v1alpha1.JobStatus{
				{JobID: "100", Type: v1alpha1.JobTypeProvision, State: v1alpha1.JobStateRunning, Timestamp: metav1.NewTime(time.Now())},
			},
			"v1",
			noAPIServerJob,
			Poll,
		),

		ginkgo.Entry("succeeded job with matching config version -> skip",
			[]v1alpha1.JobStatus{
				{JobID: "100", Type: v1alpha1.JobTypeProvision, State: v1alpha1.JobStateSucceeded, ConfigVersion: "v1", Timestamp: metav1.NewTime(time.Now())},
			},
			"v1",
			noAPIServerJob,
			Skip,
		),

		ginkgo.Entry("failed job with matching config version -> backoff",
			[]v1alpha1.JobStatus{
				{JobID: "100", Type: v1alpha1.JobTypeProvision, State: v1alpha1.JobStateFailed, ConfigVersion: "v1", Timestamp: metav1.NewTime(time.Now())},
			},
			"v1",
			noAPIServerJob,
			Backoff,
		),

		ginkgo.Entry("failed job with different config version -> trigger",
			[]v1alpha1.JobStatus{
				{JobID: "100", Type: v1alpha1.JobTypeProvision, State: v1alpha1.JobStateFailed, ConfigVersion: "v1", Timestamp: metav1.NewTime(time.Now())},
			},
			"v2",
			noAPIServerJob,
			Trigger,
		),

		ginkgo.Entry("terminal job without config version, succeeded -> skip (legacy)",
			[]v1alpha1.JobStatus{
				{JobID: "100", Type: v1alpha1.JobTypeProvision, State: v1alpha1.JobStateSucceeded, Timestamp: metav1.NewTime(time.Now())},
			},
			"v1",
			noAPIServerJob,
			Skip,
		),

		ginkgo.Entry("terminal job without config version, failed -> trigger",
			[]v1alpha1.JobStatus{
				{JobID: "100", Type: v1alpha1.JobTypeProvision, State: v1alpha1.JobStateFailed, Timestamp: metav1.NewTime(time.Now())},
			},
			"v2",
			noAPIServerJob,
			Trigger,
		),

		ginkgo.Entry("job with empty ID (trigger failed) -> trigger",
			[]v1alpha1.JobStatus{
				{JobID: "", Type: v1alpha1.JobTypeProvision, State: v1alpha1.JobStateFailed, Timestamp: metav1.NewTime(time.Now())},
			},
			"v2",
			noAPIServerJob,
			Trigger,
		),
	)
})

var _ = ginkgo.Describe("RunProvisioningLifecycle", func() {
	noAPIServerJob := func() bool { return false }

	ginkgo.It("calls statusFlush after triggering a provision job", func() {
		provider := &mockProvider{}
		resource := &v1alpha1.ComputeInstance{}
		jobs := []v1alpha1.JobStatus{}
		provState := &State{Jobs: &jobs, DesiredConfigVersion: "v1"}

		flushed := false
		statusFlush := func() error { flushed = true; return nil }

		result, err := RunProvisioningLifecycle(ctx, provider, resource, provState,
			5, 30*time.Second, nil, noAPIServerJob, statusFlush)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(30 * time.Second))
		Expect(flushed).To(BeTrue())
		Expect(*provState.Jobs).To(HaveLen(1))
	})

	ginkgo.It("logs but does not fail when statusFlush returns error", func() {
		provider := &mockProvider{}
		resource := &v1alpha1.ComputeInstance{}
		jobs := []v1alpha1.JobStatus{}
		provState := &State{Jobs: &jobs, DesiredConfigVersion: "v1"}

		statusFlush := func() error { return fmt.Errorf("status flush failed") }

		result, err := RunProvisioningLifecycle(ctx, provider, resource, provState,
			5, 30*time.Second, nil, noAPIServerJob, statusFlush)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(30 * time.Second))
		Expect(*provState.Jobs).To(HaveLen(1))
	})

	ginkgo.It("calls statusFlush on backoff retry", func() {
		provider := &mockProvider{}
		resource := &v1alpha1.ComputeInstance{}
		jobs := []v1alpha1.JobStatus{
			{JobID: "j1", Type: v1alpha1.JobTypeProvision, State: v1alpha1.JobStateFailed, ConfigVersion: "v1",
				Timestamp: metav1.NewTime(time.Now().UTC().Add(-BackoffBaseDelay - time.Minute))},
		}
		provState := &State{Jobs: &jobs, DesiredConfigVersion: "v1"}

		flushed := false
		statusFlush := func() error { flushed = true; return nil }

		result, err := RunProvisioningLifecycle(ctx, provider, resource, provState,
			5, 30*time.Second, nil, noAPIServerJob, statusFlush)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(30 * time.Second))
		Expect(flushed).To(BeTrue())
	})

	ginkgo.It("does not call statusFlush when action is Skip", func() {
		provider := &mockProvider{}
		resource := &v1alpha1.ComputeInstance{}
		jobs := []v1alpha1.JobStatus{
			{JobID: "j1", Type: v1alpha1.JobTypeProvision, State: v1alpha1.JobStateSucceeded, ConfigVersion: "v1",
				Timestamp: metav1.NewTime(time.Now().UTC())},
		}
		provState := &State{Jobs: &jobs, DesiredConfigVersion: "v1"}

		flushed := false
		statusFlush := func() error { flushed = true; return nil }

		_, err := RunProvisioningLifecycle(ctx, provider, resource, provState,
			5, 30*time.Second, nil, noAPIServerJob, statusFlush)
		Expect(err).NotTo(HaveOccurred())
		Expect(flushed).To(BeFalse())
	})

	ginkgo.It("does not call statusFlush when action is Poll", func() {
		provider := &mockProvider{}
		resource := &v1alpha1.ComputeInstance{}
		jobs := []v1alpha1.JobStatus{
			{JobID: "j1", Type: v1alpha1.JobTypeProvision, State: v1alpha1.JobStateRunning,
				Timestamp: metav1.NewTime(time.Now().UTC())},
		}
		provState := &State{Jobs: &jobs, DesiredConfigVersion: "v1"}

		flushed := false
		statusFlush := func() error { flushed = true; return nil }

		_, err := RunProvisioningLifecycle(ctx, provider, resource, provState,
			5, 30*time.Second, nil, noAPIServerJob, statusFlush)
		Expect(err).NotTo(HaveOccurred())
		Expect(flushed).To(BeFalse())
	})

	ginkgo.It("does not call statusFlush when rate-limited", func() {
		provider := &mockProvider{
			triggerProvisionFunc: func(_ context.Context, _ client.Object) (*ProvisionResult, error) {
				return nil, &RateLimitError{RetryAfter: 45 * time.Second}
			},
		}
		resource := &v1alpha1.ComputeInstance{}
		jobs := []v1alpha1.JobStatus{}
		provState := &State{Jobs: &jobs, DesiredConfigVersion: "v1"}

		flushed := false
		statusFlush := func() error { flushed = true; return nil }

		result, err := RunProvisioningLifecycle(ctx, provider, resource, provState,
			5, 30*time.Second, nil, noAPIServerJob, statusFlush)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(45 * time.Second))
		Expect(flushed).To(BeFalse())
		Expect(*provState.Jobs).To(BeEmpty())
	})

	ginkgo.It("works with nil statusFlush", func() {
		provider := &mockProvider{}
		resource := &v1alpha1.ComputeInstance{}
		jobs := []v1alpha1.JobStatus{}
		provState := &State{Jobs: &jobs, DesiredConfigVersion: "v1"}

		result, err := RunProvisioningLifecycle(ctx, provider, resource, provState,
			5, 30*time.Second, nil, noAPIServerJob, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(30 * time.Second))
		Expect(*provState.Jobs).To(HaveLen(1))
	})
})

var _ = ginkgo.Describe("RunProvisioningLifecycleWithPrepareTrigger", func() {
	noAPIServerJob := func() bool { return false }

	ginkgo.It("passes prepared variables to TriggerProvisionWithExtraVars on a new trigger", func() {
		var received map[string]any
		provider := &mockProviderWithExtraVars{
			mockProvider: &mockProvider{},
			triggerProvisionWithExtraVarsFunc: func(_ context.Context, _ client.Object, extraVars map[string]any) (*ProvisionResult, error) {
				received = extraVars
				return &ProvisionResult{JobID: "mock-job", InitialState: v1alpha1.JobStatePending}, nil
			},
		}
		resource := &v1alpha1.ComputeInstance{}
		jobs := []v1alpha1.JobStatus{}
		provState := &State{Jobs: &jobs, DesiredConfigVersion: "v1"}

		prepare := func() (map[string]any, bool, time.Duration) {
			return map[string]any{"ssh_public_key": "ssh-ed25519 resolved"}, true, 0
		}

		result, err := RunProvisioningLifecycleWithPrepareTrigger(ctx, provider, resource, provState,
			5, 30*time.Second, nil, noAPIServerJob, nil, prepare)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(30 * time.Second))
		Expect(received).To(HaveKeyWithValue("ssh_public_key", "ssh-ed25519 resolved"))
		Expect(*provState.Jobs).To(HaveLen(1))
	})

	ginkgo.It("requeues without launching when preparation is not ready", func() {
		launched := false
		provider := &mockProviderWithExtraVars{
			mockProvider: &mockProvider{},
			triggerProvisionWithExtraVarsFunc: func(context.Context, client.Object, map[string]any) (*ProvisionResult, error) {
				launched = true
				return &ProvisionResult{JobID: "mock-job", InitialState: v1alpha1.JobStatePending}, nil
			},
		}
		resource := &v1alpha1.ComputeInstance{}
		jobs := []v1alpha1.JobStatus{}
		provState := &State{Jobs: &jobs, DesiredConfigVersion: "v1"}

		prepare := func() (map[string]any, bool, time.Duration) {
			return nil, false, 2 * time.Minute
		}

		result, err := RunProvisioningLifecycleWithPrepareTrigger(ctx, provider, resource, provState,
			5, 30*time.Second, nil, noAPIServerJob, nil, prepare)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(2 * time.Minute))
		Expect(launched).To(BeFalse())
		Expect(*provState.Jobs).To(BeEmpty())
	})

	ginkgo.It("does not run preparation for Skip", func() {
		provider := &mockProvider{}
		resource := &v1alpha1.ComputeInstance{}
		jobs := []v1alpha1.JobStatus{
			{JobID: "j1", Type: v1alpha1.JobTypeProvision, State: v1alpha1.JobStateSucceeded, ConfigVersion: "v1",
				Timestamp: metav1.NewTime(time.Now().UTC())},
		}
		provState := &State{Jobs: &jobs, DesiredConfigVersion: "v1"}

		prepareRan := false
		prepare := func() (map[string]any, bool, time.Duration) {
			prepareRan = true
			return nil, true, 0
		}

		_, err := RunProvisioningLifecycleWithPrepareTrigger(ctx, provider, resource, provState,
			5, 30*time.Second, nil, noAPIServerJob, nil, prepare)
		Expect(err).NotTo(HaveOccurred())
		Expect(prepareRan).To(BeFalse())
	})

	ginkgo.It("does not run preparation for Poll", func() {
		provider := &mockProvider{}
		resource := &v1alpha1.ComputeInstance{}
		jobs := []v1alpha1.JobStatus{
			{JobID: "j1", Type: v1alpha1.JobTypeProvision, State: v1alpha1.JobStateRunning,
				Timestamp: metav1.NewTime(time.Now().UTC())},
		}
		provState := &State{Jobs: &jobs, DesiredConfigVersion: "v1"}

		prepareRan := false
		prepare := func() (map[string]any, bool, time.Duration) {
			prepareRan = true
			return nil, true, 0
		}

		_, err := RunProvisioningLifecycleWithPrepareTrigger(ctx, provider, resource, provState,
			5, 30*time.Second, nil, noAPIServerJob, nil, prepare)
		Expect(err).NotTo(HaveOccurred())
		Expect(prepareRan).To(BeFalse())
	})

	ginkgo.It("does not run preparation while Backoff is still active", func() {
		provider := &mockProvider{}
		resource := &v1alpha1.ComputeInstance{}
		jobs := []v1alpha1.JobStatus{
			{JobID: "j1", Type: v1alpha1.JobTypeProvision, State: v1alpha1.JobStateFailed, ConfigVersion: "v1",
				Timestamp: metav1.NewTime(time.Now().UTC())},
		}
		provState := &State{Jobs: &jobs, DesiredConfigVersion: "v1"}

		prepareRan := false
		prepare := func() (map[string]any, bool, time.Duration) {
			prepareRan = true
			return nil, true, 0
		}

		result, err := RunProvisioningLifecycleWithPrepareTrigger(ctx, provider, resource, provState,
			5, 30*time.Second, nil, noAPIServerJob, nil, prepare)
		Expect(err).NotTo(HaveOccurred())
		// The remaining backoff delay, not the poll interval.
		Expect(result.RequeueAfter).To(BeNumerically(">", time.Minute))
		Expect(prepareRan).To(BeFalse())
	})

	ginkgo.It("launches without preparation variables when the hook is nil", func() {
		var received map[string]any
		provider := &mockProviderWithExtraVars{
			mockProvider: &mockProvider{},
			triggerProvisionWithExtraVarsFunc: func(_ context.Context, _ client.Object, extraVars map[string]any) (*ProvisionResult, error) {
				received = extraVars
				return &ProvisionResult{JobID: "mock-job", InitialState: v1alpha1.JobStatePending}, nil
			},
		}
		resource := &v1alpha1.ComputeInstance{}
		jobs := []v1alpha1.JobStatus{}
		provState := &State{Jobs: &jobs, DesiredConfigVersion: "v1"}

		result, err := RunProvisioningLifecycleWithPrepareTrigger(ctx, provider, resource, provState,
			5, 30*time.Second, nil, noAPIServerJob, nil, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(30 * time.Second))
		Expect(received).To(BeEmpty())
	})
})

var _ = ginkgo.Describe("PollJob output callbacks", func() {
	ginkgo.It("passes successful AAP artifact outputs to the output callback", func() {
		provider := &mockProviderWithExtraVars{
			mockProvider: &mockProvider{
				getProvisionStatusFunc: func(context.Context, client.Object, string) (ProvisionStatus, error) {
					return ProvisionStatus{JobID: "job-1", State: v1alpha1.JobStateSucceeded}, nil
				},
			},
			getProvisionStatusWithExtraVarsFunc: func(context.Context, client.Object, string) (ProvisionStatusWithExtraVars, error) {
				return ProvisionStatusWithExtraVars{
					ProvisionStatus: ProvisionStatus{JobID: "job-1", State: v1alpha1.JobStateSucceeded},
					ExtraVars:       map[string]any{"l2_vni": float64(4096)},
				}, nil
			},
		}
		jobs := []v1alpha1.JobStatus{{JobID: "job-1", Type: v1alpha1.JobTypeProvision, State: v1alpha1.JobStateRunning}}
		provState := &State{Jobs: &jobs}
		var received *ProvisionStatusWithExtraVars
		callbacks := &PollCallbacks{OnSuccessWithExtraVars: func(status ProvisionStatusWithExtraVars) error {
			received = &status
			return nil
		}}

		result, err := PollJob(ctx, provider, &v1alpha1.Subnet{}, provState, &jobs[0], time.Second, callbacks)

		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(BeZero())
		Expect(received).NotTo(BeNil())
		Expect(received.ExtraVars["l2_vni"]).To(Equal(float64(4096)))
		Expect(jobs[0].State).To(Equal(v1alpha1.JobStateSucceeded))
	})

	ginkgo.It("requeues and retries when successful job outputs cannot be read", func() {
		provider := &mockProviderWithExtraVars{
			mockProvider: &mockProvider{
				getProvisionStatusFunc: func(context.Context, client.Object, string) (ProvisionStatus, error) {
					return ProvisionStatus{JobID: "job-1", State: v1alpha1.JobStateSucceeded}, nil
				},
			},
			getProvisionStatusWithExtraVarsFunc: func(context.Context, client.Object, string) (ProvisionStatusWithExtraVars, error) {
				return ProvisionStatusWithExtraVars{}, fmt.Errorf("AAP temporarily unavailable")
			},
		}
		jobs := []v1alpha1.JobStatus{{JobID: "job-1", Type: v1alpha1.JobTypeProvision, State: v1alpha1.JobStateRunning}}
		provState := &State{Jobs: &jobs}
		callbackCalled := false
		callbacks := &PollCallbacks{OnSuccessWithExtraVars: func(ProvisionStatusWithExtraVars) error {
			callbackCalled = true
			return nil
		}}

		result, err := PollJob(ctx, provider, &v1alpha1.Subnet{}, provState, &jobs[0], time.Second, callbacks)

		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(time.Second))
		Expect(callbackCalled).To(BeFalse())
		Expect(jobs[0].State).To(Equal(v1alpha1.JobStateRunning))
	})

	ginkgo.It("reports invalid successful-job outputs without invoking success callbacks", func() {
		provider := &mockProviderWithExtraVars{
			mockProvider: &mockProvider{},
			getProvisionStatusWithExtraVarsFunc: func(context.Context, client.Object, string) (ProvisionStatusWithExtraVars, error) {
				return ProvisionStatusWithExtraVars{
					ProvisionStatus: ProvisionStatus{JobID: "job-1", State: v1alpha1.JobStateSucceeded},
					ExtraVars:       map[string]any{"l2_vni": float64(1.5)},
				}, nil
			},
		}
		jobs := []v1alpha1.JobStatus{{JobID: "job-1", Type: v1alpha1.JobTypeProvision, State: v1alpha1.JobStateRunning}}
		provState := &State{Jobs: &jobs}
		outputError := ""
		successCalled := false
		callbacks := &PollCallbacks{
			OnOutputError: func(message string) { outputError = message },
			OnSuccessWithExtraVars: func(ProvisionStatusWithExtraVars) error {
				return fmt.Errorf("l2_vni is fractional")
			},
			OnSuccess: func(ProvisionStatus) { successCalled = true },
		}

		_, err := PollJob(ctx, provider, &v1alpha1.Subnet{}, provState, &jobs[0], time.Second, callbacks)

		Expect(err).NotTo(HaveOccurred())
		Expect(outputError).To(ContainSubstring("l2_vni is fractional"))
		Expect(successCalled).To(BeFalse())
		Expect(jobs[0].State).To(Equal(v1alpha1.JobStateSucceeded))
	})

	ginkgo.It("reports malformed artifacts as a terminal output error instead of retrying", func() {
		provider := &mockProviderWithExtraVars{
			mockProvider: &mockProvider{},
			getProvisionStatusWithExtraVarsFunc: func(context.Context, client.Object, string) (ProvisionStatusWithExtraVars, error) {
				return ProvisionStatusWithExtraVars{
					ProvisionStatus: ProvisionStatus{JobID: "job-1", State: v1alpha1.JobStateSucceeded},
				}, fmt.Errorf("failed to decode AAP job artifacts")
			},
		}
		jobs := []v1alpha1.JobStatus{{JobID: "job-1", Type: v1alpha1.JobTypeProvision, State: v1alpha1.JobStateRunning}}
		provState := &State{Jobs: &jobs}
		outputError := ""
		callbackCalled := false
		callbacks := &PollCallbacks{
			OnOutputError: func(message string) { outputError = message },
			OnSuccessWithExtraVars: func(ProvisionStatusWithExtraVars) error {
				callbackCalled = true
				return nil
			},
		}

		result, err := PollJob(ctx, provider, &v1alpha1.Subnet{}, provState, &jobs[0], time.Second, callbacks)

		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(BeZero())
		Expect(outputError).To(ContainSubstring("failed to retrieve provision outputs"))
		Expect(callbackCalled).To(BeFalse())
		Expect(jobs[0].State).To(Equal(v1alpha1.JobStateSucceeded))
	})
})

var _ = ginkgo.Describe("ComputeDesiredConfigVersion", func() {
	ginkgo.It("produces consistent hashes for the same input", func() {
		spec := map[string]string{"key": "value"}
		v1, err := ComputeDesiredConfigVersion(spec)
		Expect(err).NotTo(HaveOccurred())
		v2, err := ComputeDesiredConfigVersion(spec)
		Expect(err).NotTo(HaveOccurred())
		Expect(v1).To(Equal(v2))
	})

	ginkgo.It("produces different hashes for different inputs", func() {
		v1, err := ComputeDesiredConfigVersion(map[string]string{"key": "a"})
		Expect(err).NotTo(HaveOccurred())
		v2, err := ComputeDesiredConfigVersion(map[string]string{"key": "b"})
		Expect(err).NotTo(HaveOccurred())
		Expect(v1).NotTo(Equal(v2))
	})

	ginkgo.It("preserves the config hash of a ClusterOrder with an empty node image", func() {
		spec := v1alpha1.ClusterOrderSpec{NodeRequests: []v1alpha1.NodeRequest{{
			NodeSet: "workers", NumberOfNodes: 3,
		}}}
		encoded, err := json.Marshal(spec)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(encoded)).To(Equal(`{"nodeRequests":[{"nodeSet":"workers","numberOfNodes":3}]}`))
		hash, err := ComputeDesiredConfigVersion(spec)
		Expect(err).NotTo(HaveOccurred())
		Expect(hash).To(Equal("398d688e45d7741c"))

		spec.NodeRequests[0].ReleaseImage = "registry.example/ocp:4.21.0"
		withImage, err := ComputeDesiredConfigVersion(spec)
		Expect(err).NotTo(HaveOccurred())
		Expect(withImage).NotTo(Equal(hash))
	})
})

var _ = ginkgo.Describe("FindLatestJobByType", func() {
	var baseTime time.Time

	ginkgo.BeforeEach(func() {
		baseTime = time.Now().UTC()
	})

	ginkgo.It("should return nil when jobs array is empty", func() {
		jobs := []v1alpha1.JobStatus{}
		result := FindLatestJobByType(jobs, v1alpha1.JobTypeProvision)
		Expect(result).To(BeNil())
	})

	ginkgo.It("should return nil when no jobs of requested type exist", func() {
		jobs := []v1alpha1.JobStatus{
			{
				JobID:     "job1",
				Type:      v1alpha1.JobTypeDeprovision,
				Timestamp: metav1.NewTime(baseTime),
				State:     v1alpha1.JobStateRunning,
			},
		}
		result := FindLatestJobByType(jobs, v1alpha1.JobTypeProvision)
		Expect(result).To(BeNil())
	})

	ginkgo.It("should return the only job when only one job of that type exists", func() {
		jobs := []v1alpha1.JobStatus{
			{
				JobID:     "job1",
				Type:      v1alpha1.JobTypeProvision,
				Timestamp: metav1.NewTime(baseTime),
				State:     v1alpha1.JobStateRunning,
			},
		}
		result := FindLatestJobByType(jobs, v1alpha1.JobTypeProvision)
		Expect(result).NotTo(BeNil())
		Expect(result.JobID).To(Equal("job1"))
	})

	ginkgo.It("should return the job with latest timestamp when multiple jobs exist", func() {
		jobs := []v1alpha1.JobStatus{
			{
				JobID:     "job1",
				Type:      v1alpha1.JobTypeProvision,
				Timestamp: metav1.NewTime(baseTime.Add(-2 * time.Hour)),
				State:     v1alpha1.JobStateSucceeded,
			},
			{
				JobID:     "job2",
				Type:      v1alpha1.JobTypeProvision,
				Timestamp: metav1.NewTime(baseTime.Add(-1 * time.Hour)),
				State:     v1alpha1.JobStateRunning,
			},
			{
				JobID:     "job3",
				Type:      v1alpha1.JobTypeProvision,
				Timestamp: metav1.NewTime(baseTime.Add(-30 * time.Minute)),
				State:     v1alpha1.JobStatePending,
			},
		}
		result := FindLatestJobByType(jobs, v1alpha1.JobTypeProvision)
		Expect(result).NotTo(BeNil())
		Expect(result.JobID).To(Equal("job3"))
	})

	ginkgo.It("should find latest by timestamp regardless of array order", func() {
		// Jobs deliberately NOT in chronological order
		jobs := []v1alpha1.JobStatus{
			{
				JobID:     "job3",
				Type:      v1alpha1.JobTypeProvision,
				Timestamp: metav1.NewTime(baseTime.Add(-30 * time.Minute)), // Most recent
				State:     v1alpha1.JobStatePending,
			},
			{
				JobID:     "job1",
				Type:      v1alpha1.JobTypeProvision,
				Timestamp: metav1.NewTime(baseTime.Add(-2 * time.Hour)), // Oldest
				State:     v1alpha1.JobStateSucceeded,
			},
			{
				JobID:     "job2",
				Type:      v1alpha1.JobTypeProvision,
				Timestamp: metav1.NewTime(baseTime.Add(-1 * time.Hour)), // Middle
				State:     v1alpha1.JobStateRunning,
			},
		}
		result := FindLatestJobByType(jobs, v1alpha1.JobTypeProvision)
		Expect(result).NotTo(BeNil())
		Expect(result.JobID).To(Equal("job3"))
	})

	ginkgo.It("should only consider jobs of the requested type", func() {
		jobs := []v1alpha1.JobStatus{
			{
				JobID:     "provision1",
				Type:      v1alpha1.JobTypeProvision,
				Timestamp: metav1.NewTime(baseTime.Add(-2 * time.Hour)),
				State:     v1alpha1.JobStateSucceeded,
			},
			{
				JobID:     "deprovision1",
				Type:      v1alpha1.JobTypeDeprovision,
				Timestamp: metav1.NewTime(baseTime.Add(-30 * time.Minute)), // Most recent overall
				State:     v1alpha1.JobStateRunning,
			},
			{
				JobID:     "provision2",
				Type:      v1alpha1.JobTypeProvision,
				Timestamp: metav1.NewTime(baseTime.Add(-1 * time.Hour)),
				State:     v1alpha1.JobStateRunning,
			},
		}
		// Should find latest provision job, not latest overall
		result := FindLatestJobByType(jobs, v1alpha1.JobTypeProvision)
		Expect(result).NotTo(BeNil())
		Expect(result.JobID).To(Equal("provision2"))
		Expect(result.Type).To(Equal(v1alpha1.JobTypeProvision))

		// Should find latest deprovision job
		result = FindLatestJobByType(jobs, v1alpha1.JobTypeDeprovision)
		Expect(result).NotTo(BeNil())
		Expect(result.JobID).To(Equal("deprovision1"))
		Expect(result.Type).To(Equal(v1alpha1.JobTypeDeprovision))
	})

	ginkgo.It("should handle jobs with identical timestamps", func() {
		sameTime := metav1.NewTime(baseTime)
		jobs := []v1alpha1.JobStatus{
			{
				JobID:     "job1",
				Type:      v1alpha1.JobTypeProvision,
				Timestamp: sameTime,
				State:     v1alpha1.JobStateSucceeded,
			},
			{
				JobID:     "job2",
				Type:      v1alpha1.JobTypeProvision,
				Timestamp: sameTime,
				State:     v1alpha1.JobStateRunning,
			},
		}
		result := FindLatestJobByType(jobs, v1alpha1.JobTypeProvision)
		Expect(result).NotTo(BeNil())
		// When timestamps are equal, returns first one found
		Expect(result.JobID).To(Equal("job1"))
	})
})

var _ = ginkgo.Describe("FindLatestJobByTypeAndTarget", func() {
	var baseTime time.Time

	ginkgo.BeforeEach(func() {
		baseTime = time.Now().UTC()
	})

	ginkgo.It("should return nil when jobs array is empty", func() {
		jobs := []v1alpha1.JobStatus{}
		result := FindLatestJobByTypeAndTarget(jobs, v1alpha1.JobTypeProvision, "fabric")
		Expect(result).To(BeNil())
	})

	ginkgo.It("should return nil when no job matches both type and target", func() {
		jobs := []v1alpha1.JobStatus{
			{JobID: "job1", Type: v1alpha1.JobTypeProvision, Target: "k8s", Timestamp: metav1.NewTime(baseTime)},
			{JobID: "job2", Type: v1alpha1.JobTypeDeprovision, Target: "fabric", Timestamp: metav1.NewTime(baseTime)},
		}
		result := FindLatestJobByTypeAndTarget(jobs, v1alpha1.JobTypeProvision, "fabric")
		Expect(result).To(BeNil())
	})

	ginkgo.It("should find the latest job for a specific target, ignoring other targets of the same type", func() {
		jobs := []v1alpha1.JobStatus{
			{JobID: "fabric-1", Type: v1alpha1.JobTypeProvision, Target: "fabric", Timestamp: metav1.NewTime(baseTime.Add(-time.Hour))},
			{JobID: "k8s-1", Type: v1alpha1.JobTypeProvision, Target: "k8s", Timestamp: metav1.NewTime(baseTime)},
			{JobID: "fabric-2", Type: v1alpha1.JobTypeProvision, Target: "fabric", Timestamp: metav1.NewTime(baseTime.Add(-30 * time.Minute))},
		}

		fabricResult := FindLatestJobByTypeAndTarget(jobs, v1alpha1.JobTypeProvision, "fabric")
		Expect(fabricResult).NotTo(BeNil())
		Expect(fabricResult.JobID).To(Equal("fabric-2"))

		k8sResult := FindLatestJobByTypeAndTarget(jobs, v1alpha1.JobTypeProvision, "k8s")
		Expect(k8sResult).NotTo(BeNil())
		Expect(k8sResult.JobID).To(Equal("k8s-1"))
	})

	ginkgo.It("target \"\" matches only untagged jobs, not target-tagged jobs of the same type", func() {
		jobs := []v1alpha1.JobStatus{
			{JobID: "untagged", Type: v1alpha1.JobTypeProvision, Target: "", Timestamp: metav1.NewTime(baseTime.Add(-time.Hour))},
			{JobID: "fabric", Type: v1alpha1.JobTypeProvision, Target: "fabric", Timestamp: metav1.NewTime(baseTime)},
		}
		result := FindLatestJobByTypeAndTarget(jobs, v1alpha1.JobTypeProvision, "")
		Expect(result).NotTo(BeNil())
		Expect(result.JobID).To(Equal("untagged"))
	})

	ginkgo.It("FindLatestJobByType is equivalent to FindLatestJobByTypeAndTarget with target \"\"", func() {
		jobs := []v1alpha1.JobStatus{
			{JobID: "untagged-1", Type: v1alpha1.JobTypeProvision, Target: "", Timestamp: metav1.NewTime(baseTime.Add(-time.Hour))},
			{JobID: "fabric", Type: v1alpha1.JobTypeProvision, Target: "fabric", Timestamp: metav1.NewTime(baseTime)},
			{JobID: "untagged-2", Type: v1alpha1.JobTypeProvision, Target: "", Timestamp: metav1.NewTime(baseTime.Add(-30 * time.Minute))},
		}
		Expect(FindLatestJobByType(jobs, v1alpha1.JobTypeProvision)).To(Equal(FindLatestJobByTypeAndTarget(jobs, v1alpha1.JobTypeProvision, "")))
		Expect(FindLatestJobByType(jobs, v1alpha1.JobTypeProvision).JobID).To(Equal("untagged-2"))
	})
})

var _ = ginkgo.Describe("HandleBackoff", func() {
	ginkgo.It("triggers when backoff elapsed", func() {
		jobs := []v1alpha1.JobStatus{
			{JobID: "j1", Type: v1alpha1.JobTypeProvision, State: v1alpha1.JobStateFailed, ConfigVersion: "v1",
				Timestamp: metav1.NewTime(time.Now().UTC().Add(-BackoffBaseDelay - time.Minute))},
		}
		provState := &State{Jobs: &jobs, DesiredConfigVersion: "v1"}
		latestJob := &jobs[0]
		triggered := false
		result, err := HandleBackoff(ctx, provState, latestJob, func() (ctrl.Result, error) {
			triggered = true
			return ctrl.Result{RequeueAfter: BackoffBaseDelay}, nil
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(triggered).To(BeTrue())
		Expect(result.RequeueAfter).To(Equal(BackoffBaseDelay))
	})

	ginkgo.It("backs off when not enough time elapsed", func() {
		jobs := []v1alpha1.JobStatus{
			{JobID: "j1", Type: v1alpha1.JobTypeProvision, State: v1alpha1.JobStateFailed, ConfigVersion: "v1",
				Timestamp: metav1.NewTime(time.Now().UTC().Add(-30 * time.Second))},
		}
		provState := &State{Jobs: &jobs, DesiredConfigVersion: "v1"}
		latestJob := &jobs[0]
		triggered := false
		result, err := HandleBackoff(ctx, provState, latestJob, func() (ctrl.Result, error) {
			triggered = true
			return ctrl.Result{}, nil
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(triggered).To(BeFalse())
		Expect(result.RequeueAfter).To(BeNumerically("~", BackoffBaseDelay, 35*time.Second))
	})
})

var _ = ginkgo.Describe("TriggerDeprovisionJob", func() {
	const pollInterval = 30 * time.Second
	const maxHistory = 5
	resource := &v1alpha1.ClusterOrder{}

	ginkgo.It("handles DeprovisionSkipped — returns done with no requeue", func() {
		provider := &mockProvider{
			triggerDeprovisionFunc: func(_ context.Context, _ client.Object, _ []v1alpha1.JobStatus) (*DeprovisionResult, error) {
				return &DeprovisionResult{Action: DeprovisionSkipped}, nil
			},
		}
		jobs := []v1alpha1.JobStatus{}
		result, err := TriggerDeprovisionJob(ctx, provider, resource, &jobs, maxHistory, pollInterval)
		Expect(err).NotTo(HaveOccurred())
		Expect(result).To(Equal(ctrl.Result{}))
		Expect(jobs).To(BeEmpty())
	})

	ginkgo.It("handles DeprovisionWaiting — updates provision job and requeues", func() {
		provider := &mockProvider{
			triggerDeprovisionFunc: func(_ context.Context, _ client.Object, _ []v1alpha1.JobStatus) (*DeprovisionResult, error) {
				return &DeprovisionResult{
					Action: DeprovisionWaiting,
					ProvisionJobStatus: &ProvisionStatus{
						State:   v1alpha1.JobStateFailed,
						Message: "cancelled",
					},
				}, nil
			},
		}
		jobs := []v1alpha1.JobStatus{
			{JobID: "prov-1", Type: v1alpha1.JobTypeProvision, State: v1alpha1.JobStateRunning, Timestamp: metav1.NewTime(time.Now())},
		}
		result, err := TriggerDeprovisionJob(ctx, provider, resource, &jobs, maxHistory, pollInterval)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(pollInterval))
		// Provision job should be updated
		provJob := FindLatestJobByType(jobs, v1alpha1.JobTypeProvision)
		Expect(provJob.State).To(Equal(v1alpha1.JobStateFailed))
		Expect(provJob.Message).To(Equal("cancelled"))
	})

	ginkgo.It("handles DeprovisionTriggered — appends deprovision job and requeues", func() {
		provider := &mockProvider{
			triggerDeprovisionFunc: func(_ context.Context, _ client.Object, _ []v1alpha1.JobStatus) (*DeprovisionResult, error) {
				return &DeprovisionResult{
					Action:                 DeprovisionTriggered,
					JobID:                  "deprov-1",
					BlockDeletionOnFailure: true,
				}, nil
			},
		}
		jobs := []v1alpha1.JobStatus{}
		result, err := TriggerDeprovisionJob(ctx, provider, resource, &jobs, maxHistory, pollInterval)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(pollInterval))
		deprovJob := FindLatestJobByType(jobs, v1alpha1.JobTypeDeprovision)
		Expect(deprovJob).NotTo(BeNil())
		Expect(deprovJob.JobID).To(Equal("deprov-1"))
		Expect(deprovJob.State).To(Equal(v1alpha1.JobStatePending))
		Expect(deprovJob.BlockDeletionOnFailure).To(BeTrue())
	})

	ginkgo.It("handles rate-limit error — requeues with RetryAfter", func() {
		provider := &mockProvider{
			triggerDeprovisionFunc: func(_ context.Context, _ client.Object, _ []v1alpha1.JobStatus) (*DeprovisionResult, error) {
				return nil, &RateLimitError{RetryAfter: 45 * time.Second}
			},
		}
		jobs := []v1alpha1.JobStatus{}
		result, err := TriggerDeprovisionJob(ctx, provider, resource, &jobs, maxHistory, pollInterval)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(45 * time.Second))
	})

	ginkgo.It("returns error on non-rate-limit provider error", func() {
		provider := &mockProvider{
			triggerDeprovisionFunc: func(_ context.Context, _ client.Object, _ []v1alpha1.JobStatus) (*DeprovisionResult, error) {
				return nil, fmt.Errorf("connection refused")
			},
		}
		jobs := []v1alpha1.JobStatus{}
		_, err := TriggerDeprovisionJob(ctx, provider, resource, &jobs, maxHistory, pollInterval)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("connection refused"))
	})
})

var _ = ginkgo.Describe("RunDeprovisioningLifecycleWithCallbacks", func() {
	const pollInterval = 30 * time.Second
	resource := &v1alpha1.ClusterOrder{}

	ginkgo.It("defers a new trigger when the API server has an active deprovision job", func() {
		triggerCalls := 0
		provider := &mockProvider{
			triggerDeprovisionFunc: func(_ context.Context, _ client.Object, _ []v1alpha1.JobStatus) (*DeprovisionResult, error) {
				triggerCalls++
				return &DeprovisionResult{Action: DeprovisionTriggered, JobID: "unexpected"}, nil
			},
		}
		jobs := []v1alpha1.JobStatus{}
		result, done, err := RunDeprovisioningLifecycleWithCallbacks(ctx, provider, resource, &jobs, 5, pollInterval,
			&DeprovisionLifecycleCallbacks{CheckAPIServer: func() (bool, error) { return true, nil }})
		Expect(err).NotTo(HaveOccurred())
		Expect(done).To(BeFalse())
		Expect(result.RequeueAfter).To(Equal(pollInterval))
		Expect(triggerCalls).To(BeZero())
		Expect(jobs).To(BeEmpty())
	})

	ginkgo.It("returns an authoritative-read error without triggering", func() {
		triggerCalls := 0
		provider := &mockProvider{
			triggerDeprovisionFunc: func(_ context.Context, _ client.Object, _ []v1alpha1.JobStatus) (*DeprovisionResult, error) {
				triggerCalls++
				return &DeprovisionResult{Action: DeprovisionTriggered, JobID: "unexpected"}, nil
			},
		}
		jobs := []v1alpha1.JobStatus{}
		_, _, err := RunDeprovisioningLifecycleWithCallbacks(ctx, provider, resource, &jobs, 5, pollInterval,
			&DeprovisionLifecycleCallbacks{CheckAPIServer: func() (bool, error) {
				return false, fmt.Errorf("api unavailable")
			}})
		Expect(err).To(MatchError(ContainSubstring("api unavailable")))
		Expect(triggerCalls).To(BeZero())
	})

	ginkgo.It("flushes job history immediately after a successful trigger", func() {
		flushed := false
		provider := &mockProvider{
			triggerDeprovisionFunc: func(_ context.Context, _ client.Object, _ []v1alpha1.JobStatus) (*DeprovisionResult, error) {
				return &DeprovisionResult{Action: DeprovisionTriggered, JobID: "deprov-1"}, nil
			},
		}
		jobs := []v1alpha1.JobStatus{}
		result, done, err := RunDeprovisioningLifecycleWithCallbacks(ctx, provider, resource, &jobs, 5, pollInterval,
			&DeprovisionLifecycleCallbacks{OnTrigger: func() error { flushed = true; return nil }})
		Expect(err).NotTo(HaveOccurred())
		Expect(done).To(BeFalse())
		Expect(result.RequeueAfter).To(Equal(pollInterval))
		Expect(flushed).To(BeTrue())
		Expect(FindLatestJobByType(jobs, v1alpha1.JobTypeDeprovision).JobID).To(Equal("deprov-1"))
	})

	ginkgo.It("rechecks API-server history before a backoff retry", func() {
		triggerCalls := 0
		provider := &mockProvider{
			triggerDeprovisionFunc: func(_ context.Context, _ client.Object, _ []v1alpha1.JobStatus) (*DeprovisionResult, error) {
				triggerCalls++
				return &DeprovisionResult{Action: DeprovisionTriggered, JobID: "unexpected"}, nil
			},
		}
		jobs := []v1alpha1.JobStatus{{
			JobID: "failed", Type: v1alpha1.JobTypeDeprovision, State: v1alpha1.JobStateFailed,
			BlockDeletionOnFailure: true, Timestamp: metav1.NewTime(time.Now().Add(-BackoffBaseDelay - time.Second)),
		}}
		result, done, err := RunDeprovisioningLifecycleWithCallbacks(ctx, provider, resource, &jobs, 5, pollInterval,
			&DeprovisionLifecycleCallbacks{CheckAPIServer: func() (bool, error) { return true, nil }})
		Expect(err).NotTo(HaveOccurred())
		Expect(done).To(BeFalse())
		Expect(result.RequeueAfter).To(Equal(pollInterval))
		Expect(triggerCalls).To(BeZero())
	})
})

var _ = ginkgo.Describe("PollDeprovisionJob", func() {
	const pollInterval = 30 * time.Second
	resource := &v1alpha1.ClusterOrder{}

	ginkgo.It("returns done=true when job already succeeded", func() {
		jobs := []v1alpha1.JobStatus{
			{JobID: "d1", Type: v1alpha1.JobTypeDeprovision, State: v1alpha1.JobStateSucceeded, Timestamp: metav1.NewTime(time.Now())},
		}
		latestJob := &jobs[0]
		provider := &mockProvider{}
		result, done, err := PollDeprovisionJob(ctx, provider, resource, &jobs, latestJob, 10, pollInterval)
		Expect(err).NotTo(HaveOccurred())
		Expect(done).To(BeTrue())
		Expect(result).To(Equal(ctrl.Result{}))
	})

	ginkgo.It("waits for backoff when already-terminal job failed with BlockDeletionOnFailure", func() {
		jobs := []v1alpha1.JobStatus{
			{JobID: "d1", Type: v1alpha1.JobTypeDeprovision, State: v1alpha1.JobStateFailed,
				BlockDeletionOnFailure: true, Timestamp: metav1.NewTime(time.Now())},
		}
		latestJob := &jobs[0]
		provider := &mockProvider{}
		result, done, err := PollDeprovisionJob(ctx, provider, resource, &jobs, latestJob, 10, pollInterval)
		Expect(err).NotTo(HaveOccurred())
		Expect(done).To(BeFalse())
		Expect(result.RequeueAfter).To(BeNumerically(">", 0))
	})

	ginkgo.It("retries deprovision after backoff when failed with BlockDeletionOnFailure", func() {
		jobs := []v1alpha1.JobStatus{
			{JobID: "d1", Type: v1alpha1.JobTypeDeprovision, State: v1alpha1.JobStateFailed,
				BlockDeletionOnFailure: true, Timestamp: metav1.NewTime(time.Now().Add(-BackoffBaseDelay - time.Second))},
		}
		latestJob := &jobs[0]
		retryCalled := false
		provider := &mockProvider{
			triggerDeprovisionFunc: func(_ context.Context, _ client.Object, _ []v1alpha1.JobStatus) (*DeprovisionResult, error) {
				retryCalled = true
				return &DeprovisionResult{
					Action: DeprovisionTriggered,
					JobID:  "d2",
				}, nil
			},
		}
		result, done, err := PollDeprovisionJob(ctx, provider, resource, &jobs, latestJob, 10, pollInterval)
		Expect(err).NotTo(HaveOccurred())
		Expect(done).To(BeFalse())
		Expect(retryCalled).To(BeTrue())
		Expect(result.RequeueAfter).To(Equal(pollInterval))
		retryJob := FindLatestJobByType(jobs, v1alpha1.JobTypeDeprovision)
		Expect(retryJob.JobID).To(Equal("d2"))
	})

	ginkgo.It("continues polling when job is still running", func() {
		jobs := []v1alpha1.JobStatus{
			{JobID: "d1", Type: v1alpha1.JobTypeDeprovision, State: v1alpha1.JobStatePending, Timestamp: metav1.NewTime(time.Now())},
		}
		latestJob := &jobs[0]
		provider := &mockProvider{
			getDeprovisionStatusFunc: func(_ context.Context, _ client.Object, _ string) (ProvisionStatus, error) {
				return ProvisionStatus{State: v1alpha1.JobStateRunning, Message: "in progress"}, nil
			},
		}
		result, done, err := PollDeprovisionJob(ctx, provider, resource, &jobs, latestJob, 10, pollInterval)
		Expect(err).NotTo(HaveOccurred())
		Expect(done).To(BeFalse())
		Expect(result.RequeueAfter).To(Equal(pollInterval))
		// Job status should be updated
		Expect(jobs[0].State).To(Equal(v1alpha1.JobStateRunning))
		Expect(jobs[0].Message).To(Equal("in progress"))
	})

	ginkgo.It("returns done=true when poll shows job succeeded", func() {
		jobs := []v1alpha1.JobStatus{
			{JobID: "d1", Type: v1alpha1.JobTypeDeprovision, State: v1alpha1.JobStateRunning, Timestamp: metav1.NewTime(time.Now())},
		}
		latestJob := &jobs[0]
		provider := &mockProvider{
			getDeprovisionStatusFunc: func(_ context.Context, _ client.Object, _ string) (ProvisionStatus, error) {
				return ProvisionStatus{State: v1alpha1.JobStateSucceeded, Message: "done"}, nil
			},
		}
		result, done, err := PollDeprovisionJob(ctx, provider, resource, &jobs, latestJob, 10, pollInterval)
		Expect(err).NotTo(HaveOccurred())
		Expect(done).To(BeTrue())
		Expect(result).To(Equal(ctrl.Result{}))
	})

	ginkgo.It("waits for backoff when poll shows failure with BlockDeletionOnFailure", func() {
		jobs := []v1alpha1.JobStatus{
			{JobID: "d1", Type: v1alpha1.JobTypeDeprovision, State: v1alpha1.JobStateRunning,
				BlockDeletionOnFailure: true, Timestamp: metav1.NewTime(time.Now())},
		}
		latestJob := &jobs[0]
		provider := &mockProvider{
			getDeprovisionStatusFunc: func(_ context.Context, _ client.Object, _ string) (ProvisionStatus, error) {
				return ProvisionStatus{State: v1alpha1.JobStateFailed, Message: "deprovision failed"}, nil
			},
		}
		result, done, err := PollDeprovisionJob(ctx, provider, resource, &jobs, latestJob, 10, pollInterval)
		Expect(err).NotTo(HaveOccurred())
		Expect(done).To(BeFalse())
		Expect(result.RequeueAfter).To(BeNumerically("<=", BackoffBaseDelay))
		Expect(result.RequeueAfter).To(BeNumerically(">", 0))
	})

	ginkgo.It("persists error message on poll failure and requeues", func() {
		jobs := []v1alpha1.JobStatus{
			{JobID: "d1", Type: v1alpha1.JobTypeDeprovision, State: v1alpha1.JobStateRunning, Timestamp: metav1.NewTime(time.Now())},
		}
		latestJob := &jobs[0]
		provider := &mockProvider{
			getDeprovisionStatusFunc: func(_ context.Context, _ client.Object, _ string) (ProvisionStatus, error) {
				return ProvisionStatus{}, fmt.Errorf("timeout")
			},
		}
		result, done, err := PollDeprovisionJob(ctx, provider, resource, &jobs, latestJob, 10, pollInterval)
		Expect(err).NotTo(HaveOccurred())
		Expect(done).To(BeFalse())
		Expect(result.RequeueAfter).To(Equal(pollInterval))
		Expect(jobs[0].Message).To(ContainSubstring("timeout"))
	})

	ginkgo.It("allows deletion when failed without BlockDeletionOnFailure", func() {
		jobs := []v1alpha1.JobStatus{
			{JobID: "d1", Type: v1alpha1.JobTypeDeprovision, State: v1alpha1.JobStateRunning,
				BlockDeletionOnFailure: false, Timestamp: metav1.NewTime(time.Now())},
		}
		latestJob := &jobs[0]
		provider := &mockProvider{
			getDeprovisionStatusFunc: func(_ context.Context, _ client.Object, _ string) (ProvisionStatus, error) {
				return ProvisionStatus{State: v1alpha1.JobStateFailed, Message: "failed"}, nil
			},
		}
		result, done, err := PollDeprovisionJob(ctx, provider, resource, &jobs, latestJob, 10, pollInterval)
		Expect(err).NotTo(HaveOccurred())
		Expect(done).To(BeTrue())
		Expect(result).To(Equal(ctrl.Result{}))
	})
})

var _ = ginkgo.Describe("DeprovisionJobLaunchNeeded", func() {
	ginkgo.It("requests a launch when no deprovision job exists", func() {
		Expect(DeprovisionJobLaunchNeeded(nil, time.Now())).To(BeTrue())
	})

	ginkgo.It("does not request a launch while an existing job is running", func() {
		jobs := []v1alpha1.JobStatus{{
			JobID: "running-detach", Type: v1alpha1.JobTypeDeprovision,
			State: v1alpha1.JobStateRunning, Timestamp: metav1.Now(),
		}}
		Expect(DeprovisionJobLaunchNeeded(jobs, time.Now())).To(BeFalse())
	})

	ginkgo.It("requests a retry only after the blocking failure backoff expires", func() {
		now := time.Now()
		jobs := []v1alpha1.JobStatus{{
			JobID: "failed-detach", Type: v1alpha1.JobTypeDeprovision,
			State: v1alpha1.JobStateFailed, BlockDeletionOnFailure: true,
			Timestamp: metav1.NewTime(now.Add(-BackoffBaseDelay + time.Second)),
		}}
		Expect(DeprovisionJobLaunchNeeded(jobs, now)).To(BeFalse())
		Expect(DeprovisionJobLaunchNeeded(jobs, now.Add(time.Second))).To(BeTrue())
	})

	ginkgo.It("does not launch again after a terminal failure that does not block deletion", func() {
		jobs := []v1alpha1.JobStatus{{
			JobID: "failed-detach", Type: v1alpha1.JobTypeDeprovision,
			State: v1alpha1.JobStateFailed, BlockDeletionOnFailure: false,
			Timestamp: metav1.Now(),
		}}
		Expect(DeprovisionJobLaunchNeeded(jobs, time.Now().Add(time.Hour))).To(BeFalse())
	})
})

var _ = ginkgo.Describe("IsConfigApplied", func() {
	ginkgo.It("returns true when a provision job succeeded with matching config version", func() {
		jobs := []v1alpha1.JobStatus{
			{JobID: "1", Type: v1alpha1.JobTypeProvision, State: v1alpha1.JobStateSucceeded, ConfigVersion: "v1"},
		}
		Expect(IsConfigApplied(&jobs, "v1")).To(BeTrue())
	})

	ginkgo.It("returns false when no jobs exist", func() {
		jobs := []v1alpha1.JobStatus{}
		Expect(IsConfigApplied(&jobs, "v1")).To(BeFalse())
	})

	ginkgo.It("returns false when latest provision job has a different config version", func() {
		jobs := []v1alpha1.JobStatus{
			{JobID: "1", Type: v1alpha1.JobTypeProvision, State: v1alpha1.JobStateSucceeded, ConfigVersion: "v1"},
		}
		Expect(IsConfigApplied(&jobs, "v2")).To(BeFalse())
	})

	ginkgo.It("returns false when matching config version job failed", func() {
		jobs := []v1alpha1.JobStatus{
			{JobID: "1", Type: v1alpha1.JobTypeProvision, State: v1alpha1.JobStateFailed, ConfigVersion: "v2"},
		}
		Expect(IsConfigApplied(&jobs, "v2")).To(BeFalse())
	})

	ginkgo.It("returns true for legacy provision job with empty config version", func() {
		jobs := []v1alpha1.JobStatus{
			{JobID: "1", Type: v1alpha1.JobTypeProvision, State: v1alpha1.JobStateSucceeded, ConfigVersion: ""},
		}
		Expect(IsConfigApplied(&jobs, "v1")).To(BeTrue())
	})

	ginkgo.It("returns false when spec reverts to a previously applied config version (A-B-A)", func() {
		// Regression: spec goes v1 -> v2 -> v1. The old v1 provision job still
		// exists in history, but only the latest provision job (v2) should be
		// checked. Without this fix the stale v1 job would match.
		now := time.Now()
		jobs := []v1alpha1.JobStatus{
			{JobID: "1", Type: v1alpha1.JobTypeProvision, State: v1alpha1.JobStateSucceeded, ConfigVersion: "v1", Timestamp: metav1.NewTime(now.Add(-time.Minute))},
			{JobID: "2", Type: v1alpha1.JobTypeProvision, State: v1alpha1.JobStateSucceeded, ConfigVersion: "v2", Timestamp: metav1.NewTime(now)},
		}
		Expect(IsConfigApplied(&jobs, "v1")).To(BeFalse())
	})
})
