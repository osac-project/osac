/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package controller

// RBAC for observing and finalizing projected MaaS WorkloadClusters.
//
// +kubebuilder:rbac:groups=osac.openshift.io,resources=workloadclusters,verbs=get;list;watch;update
// +kubebuilder:rbac:groups=osac.openshift.io,resources=workloadclusters/status,verbs=patch
// +kubebuilder:rbac:groups=osac.openshift.io,resources=workloadclusters/finalizers,verbs=update
