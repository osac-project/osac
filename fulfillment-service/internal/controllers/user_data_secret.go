/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package controllers

import (
	"context"
	"fmt"
	"log/slog"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clnt "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// UserDataSecretSuffix is appended to a workload identifier to form the name of
// the Kubernetes Secret that carries the user data to the hub.
const UserDataSecretSuffix = "-user-data"

// UserDataSecretRequest contains the data needed to materialize the user-data
// Secret of a workload on a hub.
type UserDataSecretRequest struct {
	Client        clnt.Client
	Logger        *slog.Logger
	Namespace     string
	Name          string
	LabelKey      string
	LabelValue    string
	Owner         clnt.Object
	Source        *privatev1.UserDataSource
	SecretsClient privatev1.SecretsClient
}

// EnsureUserDataSecret creates the hub Secret that carries the user data to the
// workload. User data is materialized once: when the Secret already exists the
// source reference is not read again, so deleting the source Secret after
// provisioning does not break later reconciliations. Concurrent creation, for
// example by another controller instance during a rolling update, is treated
// as success.
func EnsureUserDataSecret(ctx context.Context, request UserDataSecretRequest) error {
	if request.Name == "" || request.Source == nil {
		return nil
	}

	existing := &corev1.Secret{}
	err := request.Client.Get(ctx, clnt.ObjectKey{
		Namespace: request.Namespace,
		Name:      request.Name,
	}, existing)
	if err == nil {
		return nil
	}
	if !apierrors.IsNotFound(err) {
		return err
	}

	userData, err := ResolveUserData(ctx, request.SecretsClient, request.Source)
	if err != nil {
		return err
	}

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: request.Namespace,
			Name:      request.Name,
			Labels:    map[string]string{request.LabelKey: request.LabelValue},
		},
		StringData: map[string]string{
			UserDataSecretKey: userData,
		},
	}
	if err := controllerutil.SetControllerReference(
		request.Owner,
		secret,
		request.Client.Scheme(),
		controllerutil.WithBlockOwnerDeletion(false),
	); err != nil {
		return fmt.Errorf("failed to set user data Secret owner reference: %w", err)
	}

	err = request.Client.Create(ctx, secret)
	if apierrors.IsAlreadyExists(err) {
		// Another controller instance created the Secret between our Get and
		// Create. The desired state is reached, so this is success.
		return nil
	}
	if err != nil {
		return err
	}
	if request.Logger != nil {
		request.Logger.DebugContext(
			ctx,
			"Created user data secret",
			slog.String("namespace", secret.GetNamespace()),
			slog.String("name", secret.GetName()),
		)
	}
	return nil
}
