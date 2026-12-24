// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

// Package simulator starts controllers that supply selected HyperShift, Cluster API,
// CAP-Agent, Assisted and Metal3/BMO responses for integration tests. It serves the small
// guest Kubernetes API surface used by endpoint readiness and real ingress automation, plus
// TLS probes for simulated management endpoints. Controllers read and update their component's
// Kubernetes resources and resume from those resources after restart.
//
// The selected profile lets installation finish, fail or wait, or holds control-plane
// availability or host release. Tests register host inventory and connect application
// requests to provider resources. The simulator does not boot hosts or provide a complete
// guest cluster; its guest API exposes only operations required by managed endpoints.
package simulator
