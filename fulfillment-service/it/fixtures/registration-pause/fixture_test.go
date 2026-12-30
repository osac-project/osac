/*
Copyright (c) 2026 Red Hat, Inc.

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

package registrationpause

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	clnt "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func TestFixture(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Registration pause fixture controls")
}

var _ = Describe("Fixture controls", func() {
	var ctx context.Context
	var client clnt.Client
	var options Options
	var saved State
	var allowed bool
	BeforeEach(func() {
		ctx = context.Background()
		allowed = true
		scheme := runtime.NewScheme()
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		Expect(appsv1.AddToScheme(scheme)).To(Succeed())
		Expect(rbacv1.AddToScheme(scheme)).To(Succeed())
		Expect(authv1.AddToScheme(scheme)).To(Succeed())
		deployment := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Namespace: "fixture", Name: "controller", UID: "deployment-uid"},
			Spec: appsv1.DeploymentSpec{
				Replicas: new(int32(1)),
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "controller"}},
				Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
					ServiceAccountName: "controller",
					Containers:         []corev1.Container{{Name: "controller", Args: []string{"start", "controller", "--sync=false"}}},
				}},
			},
		}
		client = fake.NewClientBuilder().WithScheme(scheme).WithObjects(deployment,
			&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: "fixture", Name: "controller"}},
			&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "fixture", Name: "controller-pod", Labels: map[string]string{"app": "controller"}},
				Spec: deployment.Spec.Template.Spec},
		).WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, c clnt.WithWatch, key clnt.ObjectKey, object clnt.Object, opts ...clnt.GetOption) error {
				err := c.Get(ctx, key, object, opts...)
				if deployment, ok := object.(*appsv1.Deployment); ok && err == nil {
					deployment.Status = appsv1.DeploymentStatus{ObservedGeneration: deployment.Generation, Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1}
				}
				return err
			},
			Create: func(ctx context.Context, c clnt.WithWatch, object clnt.Object, opts ...clnt.CreateOption) error {
				if review, ok := object.(*authv1.SelfSubjectAccessReview); ok {
					review.Status.Allowed = allowed
					return nil
				}
				object.SetUID(types.UID("owned-" + object.GetName()))
				return c.Create(ctx, object, opts...)
			},
		}).Build()
		options = Options{
			Client: client, Namespace: "fixture", Deployment: "controller", Container: "controller", ServiceAccount: "controller",
			RunID: "run-a", Tenant: "tenant-a", VMName: "run-owned-vm", Lifetime: time.Minute,
			Now:  func() time.Time { return time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC) },
			Save: func(state State) error { saved = state; return nil },
		}
	})

	It("installs only per-object permissions and preserves concurrent Deployment edits on cleanup", func() {
		fixture, err := Install(ctx, options)
		Expect(err).NotTo(HaveOccurred())
		Expect(saved.LeaseUID).NotTo(BeEmpty())
		role := &rbacv1.Role{}
		Expect(client.Get(ctx, clnt.ObjectKey{Namespace: saved.Namespace, Name: saved.LeaseName}, role)).To(Succeed())
		Expect(role.Rules).To(Equal([]rbacv1.PolicyRule{{APIGroups: []string{""}, Resources: []string{"configmaps"}, ResourceNames: []string{saved.LeaseName}, Verbs: []string{"get", "update"}}}))
		deployment := &appsv1.Deployment{}
		key := clnt.ObjectKey{Namespace: "fixture", Name: "controller"}
		Expect(client.Get(ctx, key, deployment)).To(Succeed())
		Expect(deployment.Spec.Template.Spec.Containers[0].Args).To(ContainElement(saved.Flag))
		deployment.Spec.Template.Spec.Containers[0].Args = append(deployment.Spec.Template.Spec.Containers[0].Args, "--sync-interval=1m")
		Expect(client.Update(ctx, deployment)).To(Succeed())
		Expect(fixture.Release(ctx)).To(Succeed())
		Expect(fixture.Release(ctx)).To(Succeed())
		Expect(fixture.Cleanup(ctx)).To(Succeed())
		Expect(fixture.Cleanup(ctx)).To(Succeed())
		Expect(client.Get(ctx, key, deployment)).To(Succeed())
		Expect(deployment.Spec.Template.Spec.Containers[0].Args).To(Equal([]string{"start", "controller", "--sync=false", "--sync-interval=1m"}))
		objects := &corev1.ConfigMapList{}
		Expect(client.List(ctx, objects)).To(Succeed())
		Expect(objects.Items).To(BeEmpty())
	})

	It("releases a bound VM only when its recorded identity matches", func() {
		fixture, err := Install(ctx, options)
		Expect(err).NotTo(HaveOccurred())
		object := &corev1.ConfigMap{}
		Expect(client.Get(ctx, clnt.ObjectKey{Namespace: saved.Namespace, Name: saved.LeaseName}, object)).To(Succeed())
		var lease map[string]any
		Expect(json.Unmarshal([]byte(object.Data["lease.json"]), &lease)).To(Succeed())
		lease["vmID"] = "vm-a"
		data, err := json.Marshal(lease)
		Expect(err).NotTo(HaveOccurred())
		object.Data["lease.json"] = string(data)
		Expect(client.Update(ctx, object)).To(Succeed())
		Expect(fixture.Bind(ctx, "vm-other")).NotTo(Succeed())
		Expect(fixture.Bind(ctx, "vm-a")).To(Succeed())
		Expect(saved.VMID).To(Equal("vm-a"))
		restored, err := Restore(options, saved)
		Expect(err).NotTo(HaveOccurred())
		Expect(restored.Release(ctx)).To(Succeed())
	})

	It("accepts an explicitly selected default ServiceAccount when the Deployment omits its name", func() {
		key := clnt.ObjectKey{Namespace: "fixture", Name: "controller"}
		deployment := &appsv1.Deployment{}
		Expect(client.Get(ctx, key, deployment)).To(Succeed())
		deployment.Spec.Template.Spec.ServiceAccountName = ""
		Expect(client.Update(ctx, deployment)).To(Succeed())
		Expect(client.Create(ctx, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: "fixture", Name: "default"}})).To(Succeed())
		options.ServiceAccount = "default"
		fixture, err := Install(ctx, options)
		Expect(err).NotTo(HaveOccurred())
		binding := &rbacv1.RoleBinding{}
		Expect(client.Get(ctx, clnt.ObjectKey{Namespace: saved.Namespace, Name: saved.LeaseName}, binding)).To(Succeed())
		Expect(binding.Subjects).To(Equal([]rbacv1.Subject{{Kind: "ServiceAccount", Namespace: "fixture", Name: "default"}}))
		Expect(fixture.Release(ctx)).To(Succeed())
		Expect(fixture.Cleanup(ctx)).To(Succeed())
		Expect(client.Get(ctx, key, deployment)).To(Succeed())
		Expect(deployment.Spec.Template.Spec.ServiceAccountName).To(BeEmpty())
	})

	It("refuses installation on permission denial without modifying the deployment", func() {
		allowed = false
		_, err := Install(ctx, options)
		Expect(err).To(HaveOccurred())
		maps := &corev1.ConfigMapList{}
		Expect(client.List(ctx, maps)).To(Succeed())
		Expect(maps.Items).To(BeEmpty())
	})

	It("does not write to Kubernetes if the ownership journal cannot be persisted", func() {
		options.Save = func(State) error { return errors.New("journal unavailable") }
		_, err := Install(ctx, options)
		Expect(err).To(HaveOccurred())
		maps := &corev1.ConfigMapList{}
		Expect(client.List(ctx, maps)).To(Succeed())
		Expect(maps.Items).To(BeEmpty())
	})

	It("reports failed object deletion after a checkpoint failure", func() {
		writes := 0
		options.Save = func(state State) error {
			writes++
			if writes >= 2 {
				return errors.New("journal unavailable")
			}
			saved = state
			return nil
		}
		options.Client = interceptor.NewClient(client.(clnt.WithWatch), interceptor.Funcs{
			Delete: func(context.Context, clnt.WithWatch, clnt.Object, ...clnt.DeleteOption) error {
				return errors.New("injected delete failure")
			},
		})
		fixture, err := Install(ctx, options)
		Expect(fixture).NotTo(BeNil())
		Expect(err).To(HaveOccurred())
		object := &corev1.ConfigMap{}
		Expect(client.Get(ctx, clnt.ObjectKey{Namespace: saved.Namespace, Name: saved.LeaseName}, object)).To(Succeed())
		Expect(saved.ObjectUIDs).NotTo(HaveKey("ConfigMap"))
		restored, restoreErr := Restore(options, saved)
		Expect(restoreErr).NotTo(HaveOccurred())
		Expect(restored.Cleanup(ctx)).To(MatchError(ContainSubstring("fixture lease ownership mismatch")))
		Expect(err).To(MatchError(ContainSubstring("ownership checkpoint unconfirmed")))
	})

	It("does not report deletion complete while an object remains", func() {
		writes := 0
		options.Save = func(state State) error {
			writes++
			if writes >= 2 {
				return errors.New("journal unavailable")
			}
			saved = state
			return nil
		}
		options.Client = interceptor.NewClient(client.(clnt.WithWatch), interceptor.Funcs{
			Delete: func(context.Context, clnt.WithWatch, clnt.Object, ...clnt.DeleteOption) error {
				return nil // Model deletion accepted but not yet completed.
			},
		})
		_, err := Install(ctx, options)
		Expect(err).To(HaveOccurred())
		object := &corev1.ConfigMap{}
		Expect(client.Get(ctx, clnt.ObjectKey{Namespace: saved.Namespace, Name: saved.LeaseName}, object)).To(Succeed())
		Expect(err).To(MatchError(ContainSubstring("object removal and ownership checkpoint unconfirmed")))
	})

	DescribeTable("confirms removal and preserves earlier journaled objects after a checkpoint failure", func(failedWrite int, object clnt.Object) {
		writes := 0
		options.Save = func(state State) error {
			writes++
			if writes == failedWrite {
				return errors.New("journal unavailable")
			}
			saved = state
			return nil
		}
		_, err := Install(ctx, options)
		Expect(err).To(MatchError(ContainSubstring("created object removal confirmed")))
		err = client.Get(ctx, clnt.ObjectKey{Namespace: saved.Namespace, Name: saved.LeaseName}, object)
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
		restored, err := Restore(options, saved)
		Expect(err).NotTo(HaveOccurred())
		Expect(restored.Cleanup(ctx)).To(Succeed())
		Expect(client.Get(ctx, clnt.ObjectKey{Namespace: saved.Namespace, Name: saved.LeaseName}, &corev1.ConfigMap{})).NotTo(Succeed())
		Expect(client.Get(ctx, clnt.ObjectKey{Namespace: saved.Namespace, Name: saved.LeaseName}, &rbacv1.Role{})).NotTo(Succeed())
		Expect(client.Get(ctx, clnt.ObjectKey{Namespace: saved.Namespace, Name: saved.LeaseName}, &rbacv1.RoleBinding{})).NotTo(Succeed())
	},
		Entry("ConfigMap", 2, &corev1.ConfigMap{}),
		Entry("Role", 3, &rbacv1.Role{}),
		Entry("RoleBinding", 4, &rbacv1.RoleBinding{}),
	)

	It("retries the ownership checkpoint when deletion fails", func() {
		writes := 0
		options.Save = func(state State) error {
			writes++
			if writes == 2 {
				return errors.New("journal temporarily unavailable")
			}
			saved = state
			return nil
		}
		options.Client = interceptor.NewClient(client.(clnt.WithWatch), interceptor.Funcs{
			Delete: func(context.Context, clnt.WithWatch, clnt.Object, ...clnt.DeleteOption) error {
				return errors.New("injected delete failure")
			},
		})
		_, err := Install(ctx, options)
		Expect(err).To(MatchError(ContainSubstring("object removal unconfirmed; use the same journal")))
		Expect(saved.ObjectUIDs["ConfigMap"]).NotTo(BeEmpty())
		restoreOptions := options
		restoreOptions.Client = client
		restored, err := Restore(restoreOptions, saved)
		Expect(err).NotTo(HaveOccurred())
		Expect(restored.Cleanup(ctx)).To(Succeed())
	})

	It("preserves an object changed after creation when its checkpoint fails", func() {
		writes := 0
		options.Save = func(state State) error {
			writes++
			if writes == 2 {
				object := &corev1.ConfigMap{}
				Expect(client.Get(ctx, clnt.ObjectKey{Namespace: state.Namespace, Name: state.LeaseName}, object)).To(Succeed())
				object.Annotations = map[string]string{"other": "retained"}
				Expect(client.Update(ctx, object)).To(Succeed())
				return errors.New("journal unavailable")
			}
			saved = state
			return nil
		}
		_, err := Install(ctx, options)
		Expect(err).To(MatchError(ContainSubstring("object removal unconfirmed")))
		object := &corev1.ConfigMap{}
		Expect(client.Get(ctx, clnt.ObjectKey{Namespace: saved.Namespace, Name: saved.LeaseName}, object)).To(Succeed())
		Expect(object.Annotations).To(HaveKeyWithValue("other", "retained"))
		restored, err := Restore(options, saved)
		Expect(err).NotTo(HaveOccurred())
		Expect(restored.Cleanup(ctx)).To(MatchError(ContainSubstring("fixture object content changed")))
	})

	It("recovers and cleans up an install interrupted after partial setup", func() {
		var interruptedState State
		interrupted := options
		interrupted.Save = func(state State) error { interruptedState = state; return nil }
		interrupted.Client = interceptor.NewClient(client.(clnt.WithWatch), interceptor.Funcs{
			Create: func(ctx context.Context, c clnt.WithWatch, object clnt.Object, opts ...clnt.CreateOption) error {
				if _, ok := object.(*rbacv1.Role); ok {
					return apierrors.NewForbidden(schema.GroupResource{Group: "rbac.authorization.k8s.io", Resource: "roles"}, object.GetName(), errors.New("injected partial failure"))
				}
				return c.Create(ctx, object, opts...)
			},
		})
		fixture, err := Install(ctx, interrupted)
		Expect(err).To(HaveOccurred())
		Expect(fixture).NotTo(BeNil())
		Expect(interruptedState.ObjectUIDs).To(HaveKey("ConfigMap"))
		restorable := options
		restorable.Save = func(State) error { return nil }
		restored, err := Restore(restorable, interruptedState)
		Expect(err).NotTo(HaveOccurred())
		Expect(restored.Cleanup(ctx)).To(Succeed())
		maps := &corev1.ConfigMapList{}
		Expect(client.List(ctx, maps)).To(Succeed())
		Expect(maps.Items).To(BeEmpty())
	})

	It("preserves a replaced lease during release and cleanup", func() {
		fixture, err := Install(ctx, options)
		Expect(err).NotTo(HaveOccurred())
		object := &corev1.ConfigMap{}
		Expect(client.Get(ctx, clnt.ObjectKey{Namespace: saved.Namespace, Name: saved.LeaseName}, object)).To(Succeed())
		Expect(client.Delete(ctx, object)).To(Succeed())
		object.ResourceVersion = ""
		object.UID = "replacement"
		// The admission double assigns UIDs; use Update after recreation to model replacement.
		Expect(client.Create(ctx, object)).To(Succeed())
		object.UID = "replacement"
		Expect(client.Update(ctx, object)).To(Succeed())
		Expect(fixture.Release(ctx)).To(MatchError(ContainSubstring("fixture lease ownership mismatch")))
		Expect(fixture.Cleanup(ctx)).To(MatchError(ContainSubstring("fixture lease ownership mismatch")))
		Expect(client.Get(ctx, clnt.ObjectKeyFromObject(object), object)).To(Succeed())
	})

	It("refuses overlapping installations without replacing the original lease", func() {
		fixture, err := Install(ctx, options)
		Expect(err).NotTo(HaveOccurred())
		original := fixture.Snapshot()
		_, err = Install(ctx, options)
		Expect(err).To(HaveOccurred())
		Expect(saved.LeaseUID).To(Equal(original.LeaseUID))
	})

	It("preserves a replacement Deployment", func() {
		fixture, err := Install(ctx, options)
		Expect(err).NotTo(HaveOccurred())
		deployment := &appsv1.Deployment{}
		key := clnt.ObjectKey{Namespace: "fixture", Name: "controller"}
		Expect(client.Get(ctx, key, deployment)).To(Succeed())
		deployment.UID = "replacement"
		Expect(client.Update(ctx, deployment)).To(Succeed())
		Expect(fixture.Release(ctx)).To(MatchError(ContainSubstring("fixture controller Deployment identity mismatch")))
		Expect(fixture.Cleanup(ctx)).To(MatchError(ContainSubstring("fixture controller Deployment identity mismatch")))
	})

	It("does not clean up a controller whose fixture argument was changed", func() {
		fixture, err := Install(ctx, options)
		Expect(err).NotTo(HaveOccurred())
		deployment := &appsv1.Deployment{}
		key := clnt.ObjectKey{Namespace: "fixture", Name: "controller"}
		Expect(client.Get(ctx, key, deployment)).To(Succeed())
		deployment.Spec.Template.Spec.Containers[0].Args = []string{"start", "controller", "--test-volume-registration-hold=other/lease@uid"}
		Expect(client.Update(ctx, deployment)).To(Succeed())
		Expect(fixture.Cleanup(ctx)).To(MatchError(ContainSubstring("controller fixture argument changed")))
		Expect(client.Get(ctx, key, deployment)).To(Succeed())
		Expect(deployment.Spec.Template.Spec.Containers[0].Args).To(ContainElement("--test-volume-registration-hold=other/lease@uid"))
	})

	It("cleans up an overlapped install's own objects while another run stays live", func() {
		winner, err := Install(ctx, options)
		Expect(err).NotTo(HaveOccurred())
		winnerFlag := winner.Snapshot().Flag

		var loserState State
		loserOptions := options
		loserOptions.RunID = "run-b"
		loserOptions.VMName = "run-owned-vm-b"
		loserOptions.Save = func(state State) error { loserState = state; return nil }
		loserOptions.Client = interceptor.NewClient(client.(clnt.WithWatch), interceptor.Funcs{
			Get: func(ctx context.Context, c clnt.WithWatch, key clnt.ObjectKey, object clnt.Object, opts ...clnt.GetOption) error {
				err := c.Get(ctx, key, object, opts...)
				if deployment, ok := object.(*appsv1.Deployment); ok && err == nil {
					filtered := make([]string, 0, len(deployment.Spec.Template.Spec.Containers[0].Args))
					for _, arg := range deployment.Spec.Template.Spec.Containers[0].Args {
						if arg != winnerFlag {
							filtered = append(filtered, arg)
						}
					}
					deployment.Spec.Template.Spec.Containers[0].Args = filtered
				}
				return err
			},
			Patch: func(context.Context, clnt.WithWatch, clnt.Object, clnt.Patch, ...clnt.PatchOption) error {
				return apierrors.NewConflict(schema.GroupResource{Group: "apps", Resource: "deployments"}, "controller", errors.New("concurrent edit"))
			},
		})
		loser, err := Install(ctx, loserOptions)
		Expect(err).To(HaveOccurred())
		Expect(loser).NotTo(BeNil())
		Expect(loserState.FlagInstalled).To(BeFalse())

		deployment := &appsv1.Deployment{}
		key := clnt.ObjectKey{Namespace: "fixture", Name: "controller"}
		Expect(client.Get(ctx, key, deployment)).To(Succeed())
		Expect(deployment.Spec.Template.Spec.Containers[0].Args).To(ContainElement(winnerFlag))
		Expect(deployment.Spec.Template.Spec.Containers[0].Args).NotTo(ContainElement(loserState.Flag))

		restoreOptions := options
		restoreOptions.Save = func(State) error { return nil }
		restored, err := Restore(restoreOptions, loserState)
		Expect(err).NotTo(HaveOccurred())
		Expect(restored.Cleanup(ctx)).To(Succeed())

		err = client.Get(ctx, clnt.ObjectKey{Namespace: loserState.Namespace, Name: loserState.LeaseName}, &corev1.ConfigMap{})
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
		winnerState := winner.Snapshot()
		Expect(client.Get(ctx, clnt.ObjectKey{Namespace: winnerState.Namespace, Name: winnerState.LeaseName}, &corev1.ConfigMap{})).To(Succeed())
		Expect(winner.Cleanup(ctx)).To(Succeed())
	})

	It("keeps the lease during an unfinished rollout", func() {
		fixture, err := Install(ctx, options)
		Expect(err).NotTo(HaveOccurred())
		pods := &corev1.PodList{}
		Expect(client.List(ctx, pods)).To(Succeed())
		pods.Items[0].Spec.Containers[0].Args = append(pods.Items[0].Spec.Containers[0].Args, fixture.Snapshot().Flag)
		Expect(client.Update(ctx, &pods.Items[0])).To(Succeed())
		Expect(fixture.Cleanup(ctx)).NotTo(Succeed())
		object := &corev1.ConfigMap{}
		Expect(client.Get(ctx, clnt.ObjectKey{Namespace: saved.Namespace, Name: saved.LeaseName}, object)).To(Succeed())
	})

	It("rejects restoration to a different deployment target", func() {
		fixture, err := Install(ctx, options)
		Expect(err).NotTo(HaveOccurred())
		options.Namespace = "other"
		_, err = Restore(options, fixture.Snapshot())
		Expect(err).To(HaveOccurred())
	})

	DescribeTable("rejects incomplete or unbounded setup", func(edit func(*Options)) {
		edit(&options)
		_, err := Install(ctx, options)
		Expect(err).To(HaveOccurred())
	},
		Entry("implicit namespace", func(o *Options) { o.Namespace = "" }),
		Entry("missing deployment", func(o *Options) { o.Deployment = "" }),
		Entry("missing container", func(o *Options) { o.Container = "" }),
		Entry("missing ServiceAccount", func(o *Options) { o.ServiceAccount = "" }),
		Entry("invalid run ID", func(o *Options) { o.RunID = "Not A Label!" }),
		Entry("missing tenant", func(o *Options) { o.Tenant = "" }),
		Entry("missing journal", func(o *Options) { o.Save = nil }),
		Entry("negative lifetime", func(o *Options) { o.Lifetime = -time.Second }),
		Entry("overlong lifetime", func(o *Options) { o.Lifetime = time.Hour }),
	)

	It("does not admit a VM using an expired reservation even after rollout completes", func() {
		fixture, err := Install(ctx, options)
		Expect(err).NotTo(HaveOccurred())
		pods := &corev1.PodList{}
		Expect(client.List(ctx, pods)).To(Succeed())
		pods.Items[0].Spec.Containers[0].Args = append(pods.Items[0].Spec.Containers[0].Args, fixture.Snapshot().Flag)
		Expect(client.Update(ctx, &pods.Items[0])).To(Succeed())
		ready, err := fixture.Ready(ctx, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(ready).To(BeTrue())
		options.Now = func() time.Time { return time.Date(2026, 12, 22, 12, 2, 0, 0, time.UTC) }
		restored, err := Restore(options, fixture.Snapshot())
		Expect(err).NotTo(HaveOccurred())
		ready, err = restored.Ready(ctx, true)
		Expect(err).To(HaveOccurred())
		Expect(ready).To(BeFalse())
		Expect(restored.Release(ctx)).To(Succeed())
	})

	It("does not report readiness when the reservation expires during the Pod check", func() {
		fixture, err := Install(ctx, options)
		Expect(err).NotTo(HaveOccurred())
		pods := &corev1.PodList{}
		Expect(client.List(ctx, pods)).To(Succeed())
		pods.Items[0].Spec.Containers[0].Args = append(pods.Items[0].Spec.Containers[0].Args, fixture.Snapshot().Flag)
		Expect(client.Update(ctx, &pods.Items[0])).To(Succeed())
		clock := time.Date(2026, 12, 22, 12, 0, 30, 0, time.UTC)
		options.Now = func() time.Time { return clock }
		options.Client = interceptor.NewClient(client.(clnt.WithWatch), interceptor.Funcs{
			List: func(ctx context.Context, c clnt.WithWatch, list clnt.ObjectList, opts ...clnt.ListOption) error {
				clock = time.Date(2026, 12, 22, 12, 1, 30, 0, time.UTC)
				return c.List(ctx, list, opts...)
			},
		})
		restored, err := Restore(options, fixture.Snapshot())
		Expect(err).NotTo(HaveOccurred())
		ready, err := restored.Ready(ctx, true)
		Expect(err).To(HaveOccurred())
		Expect(err).To(MatchError(ContainSubstring("fixture reservation is not active")))
		Expect(ready).To(BeFalse())
	})

	It("re-reads a concurrent binding before releasing without undoing that binding", func() {
		fixture, err := Install(ctx, options)
		Expect(err).NotTo(HaveOccurred())
		calls := 0
		wrapped := interceptor.NewClient(client.(clnt.WithWatch), interceptor.Funcs{
			Update: func(ctx context.Context, c clnt.WithWatch, object clnt.Object, opts ...clnt.UpdateOption) error {
				calls++
				if calls == 1 {
					current := &corev1.ConfigMap{}
					Expect(c.Get(ctx, clnt.ObjectKeyFromObject(object), current)).To(Succeed())
					var document map[string]any
					Expect(json.Unmarshal([]byte(current.Data["lease.json"]), &document)).To(Succeed())
					document["vmID"] = "bound-during-release"
					data, err := json.Marshal(document)
					Expect(err).NotTo(HaveOccurred())
					current.Data["lease.json"] = string(data)
					Expect(c.Update(ctx, current)).To(Succeed())
					return apierrors.NewConflict(schema.GroupResource{Resource: "configmaps"}, object.GetName(), errors.New("conflict"))
				}
				return c.Update(ctx, object, opts...)
			},
		})
		options.Client = wrapped
		restored, err := Restore(options, fixture.Snapshot())
		Expect(err).NotTo(HaveOccurred())
		Expect(restored.Release(ctx)).To(Succeed())
		Expect(calls).To(Equal(2))
		Expect(restored.Bind(ctx, "bound-during-release")).To(Succeed())
	})

	It("does not overwrite a concurrent controller argument edit when installing", func() {
		options.Client = interceptor.NewClient(client.(clnt.WithWatch), interceptor.Funcs{
			Patch: func(ctx context.Context, c clnt.WithWatch, object clnt.Object, patch clnt.Patch, opts ...clnt.PatchOption) error {
				current := &appsv1.Deployment{}
				Expect(c.Get(ctx, clnt.ObjectKeyFromObject(object), current)).To(Succeed())
				current.Spec.Template.Spec.Containers[0].Args = append(current.Spec.Template.Spec.Containers[0].Args, "--sync-interval=2m")
				Expect(c.Update(ctx, current)).To(Succeed())
				return c.Patch(ctx, object, patch, opts...)
			},
		})
		fixture, err := Install(ctx, options)
		Expect(err).To(HaveOccurred())
		Expect(fixture).NotTo(BeNil())
		deployment := &appsv1.Deployment{}
		Expect(client.Get(ctx, clnt.ObjectKey{Namespace: "fixture", Name: "controller"}, deployment)).To(Succeed())
		Expect(deployment.Spec.Template.Spec.Containers[0].Args).To(ContainElement("--sync-interval=2m"))
		Expect(deployment.Spec.Template.Spec.Containers[0].Args).NotTo(ContainElement(fixture.Snapshot().Flag))
		options.Client = client
		restored, err := Restore(options, fixture.Snapshot())
		Expect(err).NotTo(HaveOccurred())
		Expect(restored.Cleanup(ctx)).To(Succeed())
	})

	DescribeTable("preserves same-UID fixture objects edited after installation", func(kind string) {
		fixture, err := Install(ctx, options)
		Expect(err).NotTo(HaveOccurred())
		key := clnt.ObjectKey{Namespace: saved.Namespace, Name: saved.LeaseName}
		var object clnt.Object
		switch kind {
		case "role":
			role := &rbacv1.Role{}
			Expect(client.Get(ctx, key, role)).To(Succeed())
			role.Rules = append(role.Rules, rbacv1.PolicyRule{APIGroups: []string{""}, Resources: []string{"secrets"}, Verbs: []string{"get"}})
			object = role
		case "binding":
			binding := &rbacv1.RoleBinding{}
			Expect(client.Get(ctx, key, binding)).To(Succeed())
			binding.Subjects = append(binding.Subjects, rbacv1.Subject{Kind: "ServiceAccount", Name: "other", Namespace: "fixture"})
			object = binding
		default:
			configmap := &corev1.ConfigMap{}
			Expect(client.Get(ctx, key, configmap)).To(Succeed())
			if kind == "data" {
				configmap.Data["retained-operator-data"] = "do-not-delete"
			} else {
				configmap.Annotations = map[string]string{"operator-owned": "retained"}
			}
			object = configmap
		}
		Expect(client.Update(ctx, object)).To(Succeed())
		originalUID := object.GetUID()
		Expect(fixture.Cleanup(ctx)).NotTo(Succeed())
		Expect(client.Get(ctx, key, object)).To(Succeed())
		Expect(object.GetUID()).To(Equal(originalUID))
	},
		Entry("Role permissions", "role"),
		Entry("RoleBinding subjects", "binding"),
		Entry("ConfigMap data", "data"),
		Entry("operator annotations", "annotations"),
	)
})
