// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

// Package virt supplies a thin Kind virt/address-discovery stub for VMaaS.
//
// Real AWX create/delete playbooks still own VirtualMachine objects. This
// package only synthesizes a Running VirtualMachineInstance with a tenant
// interface address inside the Subnet overlay range so the real
// ComputeInstance controller can finish address discovery and Fabric bind.
// It is not a KubeVirt or guest dataplane emulator.
package virt
