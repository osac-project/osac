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

package controller

import (
	"context"
	"errors"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/rest"
	clnt "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/fulfillment-service/internal/controllers/computeinstance"
)

func loadTestRegistrationHold(ctx context.Context, reference string, newClient func() (clnt.Client, error)) (computeinstance.RegistrationHold, error) {
	if reference == "" {
		return nil, nil
	}
	location, uid, found := strings.Cut(reference, "@")
	namespace, name, namespaced := strings.Cut(location, "/")
	if !found || !namespaced || uid == "" || strings.ContainsAny(uid, "@/ \t\r\n") ||
		len(validation.IsDNS1123Label(namespace)) != 0 || len(validation.IsDNS1123Subdomain(name)) != 0 {
		return nil, errors.New("test-volume-registration-hold must be namespace/name@uid")
	}
	client, err := newClient()
	if err != nil {
		return nil, errors.New("cannot create test registration hold client")
	}
	return computeinstance.NewTestRegistrationHold(ctx, computeinstance.TestRegistrationHoldOptions{
		Client: client, ConfigMap: clnt.ObjectKey{Namespace: namespace, Name: name}, UID: types.UID(uid), Now: time.Now,
	})
}

func newTestRegistrationHoldClient() (clnt.Client, error) {
	config, err := rest.InClusterConfig()
	if err != nil {
		return nil, err
	}
	config.Timeout = 5 * time.Second
	return clnt.New(config, clnt.Options{})
}
