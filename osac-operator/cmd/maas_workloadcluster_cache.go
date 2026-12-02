/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package main

import (
	v1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func maasWorkloadClusterCacheOptions(namespace string) cache.Options {
	return cache.Options{
		ByObject: map[client.Object]cache.ByObject{
			&v1alpha1.WorkloadCluster{}: {
				Namespaces: map[string]cache.Config{namespace: {}},
			},
		},
	}
}

func mergeCacheOptions(options ...cache.Options) cache.Options {
	merged := cache.Options{ByObject: make(map[client.Object]cache.ByObject)}
	for _, option := range options {
		for object, config := range option.ByObject {
			merged.ByObject[object] = config
		}
	}
	return merged
}
