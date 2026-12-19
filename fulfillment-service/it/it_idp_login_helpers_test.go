/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package it

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func TestWaitForOIDCIssuerRetriesTransientResponses(t *testing.T) {
	var requests atomic.Int32
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) == 1 {
			http.Error(w, "route not ready", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"issuer": server.URL + "/realms/master"})
	}))
	defer server.Close()

	issuer := server.URL + "/realms/master"
	endpoint := issuer + "/.well-known/openid-configuration"
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := waitForOIDCIssuer(ctx, server.Client(), endpoint, issuer, time.Millisecond); err != nil {
		t.Fatalf("waitForOIDCIssuer() error = %v", err)
	}
	if got := requests.Load(); got < 2 {
		t.Fatalf("discovery requests = %d, want at least 2", got)
	}
}

func TestWaitForKCRollout(t *testing.T) {
	const namespace, name = "keycloak", "keycloak-service"
	selector := &metav1.LabelSelector{MatchLabels: map[string]string{"app": name}}
	one, zero := int32(1), int32(0)
	for _, tc := range []struct {
		name         string
		replicas     *int32
		adjustStatus func(*appsv1.DeploymentStatus)
		keepOldPod   bool
		terminating  bool
		wantPolls    int
	}{
		{name: "old pod terminating after all counts converge", keepOldPod: true, terminating: true, wantPolls: 2},
		{name: "old pod still present after all counts converge", keepOldPod: true, wantPolls: 2},
		{name: "scaled to zero with a pod terminating", replicas: &zero, keepOldPod: true, terminating: true, wantPolls: 2},
		{name: "stale generation", replicas: &one, wantPolls: 2, adjustStatus: func(s *appsv1.DeploymentStatus) {
			s.ObservedGeneration--
		}},
		{name: "surge replicas", replicas: &one, wantPolls: 2, adjustStatus: func(s *appsv1.DeploymentStatus) {
			s.Replicas++
		}},
		{name: "ready but not yet available", replicas: &one, wantPolls: 2, adjustStatus: func(s *appsv1.DeploymentStatus) {
			s.AvailableReplicas--
			s.UnavailableReplicas++
		}},
		{name: "default replicas with unrelated matching pod", wantPolls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				desired := one
				if tc.replicas != nil {
					desired = *tc.replicas
				}
				dep := appsv1.Deployment{
					ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, UID: "deployment", Generation: 2},
					Spec: appsv1.DeploymentSpec{
						Replicas: tc.replicas,
						Selector: selector,
						Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: selector.MatchLabels}},
					},
					Status: appsv1.DeploymentStatus{
						ObservedGeneration: 2, UpdatedReplicas: desired, Replicas: desired,
						ReadyReplicas: desired, AvailableReplicas: desired,
					},
				}
				depOwner := metav1.NewControllerRef(&dep, appsv1.SchemeGroupVersion.WithKind("Deployment"))
				current := appsv1.ReplicaSet{
					ObjectMeta: metav1.ObjectMeta{
						Name: name + "-current", Namespace: namespace, UID: "current", OwnerReferences: []metav1.OwnerReference{*depOwner},
					},
					Spec: appsv1.ReplicaSetSpec{Template: *dep.Spec.Template.DeepCopy()},
				}
				current.Spec.Template.Labels[appsv1.DefaultDeploymentUniqueLabelKey] = "current"
				old := current.DeepCopy()
				old.Name, old.UID = name+"-old", "old"
				old.Spec.Template.Labels[appsv1.DefaultDeploymentUniqueLabelKey] = "old"
				old.Spec.Template.Annotations = map[string]string{"revision": "previous"}

				podFor := func(rs *appsv1.ReplicaSet) corev1.Pod {
					return corev1.Pod{ObjectMeta: metav1.ObjectMeta{
						Name: rs.Name + "-pod", Namespace: namespace, Labels: rs.Spec.Template.Labels,
						OwnerReferences: []metav1.OwnerReference{
							*metav1.NewControllerRef(rs, appsv1.SchemeGroupVersion.WithKind("ReplicaSet")),
						},
					}}
				}
				pods := []corev1.Pod{{ObjectMeta: metav1.ObjectMeta{
					Name: "unrelated", Namespace: namespace, Labels: selector.MatchLabels,
				}}}
				if desired > 0 {
					pods = append(pods, podFor(&current))
				}
				initialPods := append([]corev1.Pod(nil), pods...)
				if tc.keepOldPod {
					rs := old
					if desired == 0 {
						rs = &current
					}
					pod := podFor(rs)
					if tc.terminating {
						now := metav1.Now()
						pod.DeletionTimestamp = &now
					}
					initialPods = append(initialPods, pod)
				}
				polls := 0
				transport := rolloutTestTransport(func(request *http.Request) (*http.Response, error) {
					var object any
					switch request.URL.Path {
					case "/apis/apps/v1/namespaces/" + namespace + "/deployments/" + name:
						polls++
						if polls > tc.wantPolls {
							t.Fatalf("rollout still waiting after ready state on poll %d", polls-1)
						}
						snapshot := dep.DeepCopy()
						if polls == 1 && tc.adjustStatus != nil {
							tc.adjustStatus(&snapshot.Status)
						}
						object = snapshot
					case "/apis/apps/v1/namespaces/" + namespace + "/replicasets":
						object = &appsv1.ReplicaSetList{Items: []appsv1.ReplicaSet{current, *old}}
					case "/api/v1/namespaces/" + namespace + "/pods":
						items := pods
						if polls == 1 {
							items = initialPods
						}
						object = &corev1.PodList{Items: items}
					default:
						t.Fatalf("unexpected Kubernetes request: %s", request.URL)
					}
					if request.URL.Query().Get("labelSelector") != "" &&
						request.URL.Query().Get("labelSelector") != "app="+name {
						t.Fatalf("unexpected Kubernetes selector: %s", request.URL)
					}
					body, err := json.Marshal(object)
					if err != nil {
						t.Fatal(err)
					}
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": {"application/json"}},
						Body:       io.NopCloser(bytes.NewReader(body)),
					}, nil
				})
				client, err := kubernetes.NewForConfig(&rest.Config{Host: "https://kube.test", Transport: transport})
				if err != nil {
					t.Fatal(err)
				}
				tool := Tool{kubeClientSet: client, logger: slog.New(slog.DiscardHandler)}
				if err := tool.waitForKCRollout(t.Context(), namespace, name); err != nil {
					t.Fatal(err)
				}
				if polls != tc.wantPolls {
					t.Fatalf("waitForKCRollout returned success on poll %d, want poll %d", polls, tc.wantPolls)
				}
			})
		})
	}
}

type rolloutTestTransport func(*http.Request) (*http.Response, error)

func (f rolloutTestTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}
