/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package main

import (
	"testing"

	"google.golang.org/grpc"

	v1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	corev1 "k8s.io/api/core/v1"
)

func TestWorkloadClusterCacheIsNamespaceScoped(t *testing.T) {
	options := workloadClusterCacheOptions("osac")
	if len(options.ByObject) != 1 {
		t.Fatalf("cache objects = %d, want one", len(options.ByObject))
	}
	for object, config := range options.ByObject {
		if _, ok := object.(*v1alpha1.WorkloadCluster); !ok {
			t.Fatalf("cache object type = %T, want *WorkloadCluster", object)
		}
		if len(config.Namespaces) != 1 {
			t.Fatalf("WorkloadCluster cache namespaces = %v, want only osac", config.Namespaces)
		}
		if _, ok := config.Namespaces["osac"]; !ok {
			t.Fatalf("WorkloadCluster cache namespaces = %v, want only osac", config.Namespaces)
		}
	}
}

func TestMergeCacheOptionsPreservesObjectScopes(t *testing.T) {
	workloadClusterOptions := workloadClusterCacheOptions("osac")
	trustOptions := fulfillmentTrustCacheOptions("osac", "fulfillment-trust", "osac")
	merged := mergeCacheOptions(workloadClusterOptions, trustOptions)
	if len(merged.ByObject) != 2 {
		t.Fatalf("merged cache objects = %d, want WorkloadCluster and ConfigMap", len(merged.ByObject))
	}
	for object := range merged.ByObject {
		switch object.(type) {
		case *v1alpha1.WorkloadCluster, *corev1.ConfigMap:
		default:
			t.Fatalf("unexpected cache object type %T", object)
		}
	}
}

func TestWorkloadClusterControllersSkipUnconfiguredNamespace(t *testing.T) {
	t.Setenv(envWorkloadClusterNamespace, "")
	if err := setupWorkloadClusterControllers(nil, &grpc.ClientConn{}); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envWorkloadClusterNamespace, "osac")
	if err := setupWorkloadClusterControllers(nil, nil); err != nil {
		t.Fatal(err)
	}
}
