/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package serviceaccounts

import (
	"strings"

	"github.com/gobuffalo/flect"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
)

const VMViewerRoleID = "edae242d-eaa7-4909-bb46-4ad88feb8f44"

// VMEditorRoleID is the shared compute-instance-editor workload role.
// Only the designated support account may receive it as a service account.
const VMEditorRoleID = "11c91bfe-5548-46f9-8efb-1f013b6df3dc"

// The predefined workload roles are seeded by 20261210180733. Pin their
// identities, not just their names: the migration preserves name collisions.
// These roles are assignable to the designated support account only. They
// never grant permissions to direct service-account logins.
var workloadRoles = map[string]string{
	"compute-instance-viewer":    VMViewerRoleID,
	"compute-instance-editor":    VMEditorRoleID,
	"cluster-viewer":             "42d468c7-7a10-4a9d-8dd4-2b76c6a70bc3",
	"cluster-editor":             "aeed51c1-36a0-471c-aad5-29d71fec4bd5",
	"bare-metal-instance-viewer": "78cc0a04-39a5-4248-8054-626a3c15ea0e",
	"bare-metal-instance-editor": "84ced2bf-b9a1-48d0-ad51-884036bf9624",
	"volume-viewer":              "dc3a4816-5d0e-4c69-acaf-f8742850c9d8",
	"volume-editor":              "078919bd-6a2a-43f9-80e1-611aa2d146e5",
}

func WorkloadRoleID(name string) string { return workloadRoles[name] }

// Workload identifies a standard public CRUD method by its generated service
// descriptor and predefined workload roles. A method name alone (e.g.
// Roles/Create) or a wildcard permission is never enough.
type Workload struct {
	Kind, RolePrefix, Verb string
}

func (w Workload) Read() bool { return w.Verb == "List" || w.Verb == "Get" }

func WorkloadFor(method string) (Workload, bool) {
	service, verb, ok := strings.Cut(strings.TrimPrefix(method, "/"), "/")
	if !ok || !strings.HasPrefix(service, "osac.public.v1.") {
		return Workload{}, false
	}
	switch verb {
	case "Get", "List", "Create", "Update", "Delete":
	default:
		return Workload{}, false
	}
	desc, err := protoregistry.GlobalFiles.FindDescriptorByName(protoreflect.FullName(service))
	svc, ok := desc.(protoreflect.ServiceDescriptor)
	if err != nil || !ok || svc.Methods().ByName(protoreflect.Name(verb)) == nil {
		return Workload{}, false
	}
	get := svc.Methods().ByName("Get")
	if get == nil {
		return Workload{}, false
	}
	field := get.Output().Fields().ByName("object")
	if field == nil || field.Message() == nil {
		return Workload{}, false
	}
	kind := string(field.Message().Name())
	prefix := strings.ReplaceAll(flect.Underscore(kind), "_", "-")
	w := Workload{Kind: kind, RolePrefix: prefix, Verb: verb}
	return w, service == "osac.public.v1."+flect.Pluralize(kind) && workloadRoles[prefix+"-viewer"] != "" && workloadRoles[prefix+"-editor"] != ""
}

func IsAssignableRole(name string) bool {
	if WorkloadRoleID(name) != "" {
		return true
	}
	switch name {
	case "tenant-automation", "tenant-idp-manager", "tenant-admin", "osac-csi-driver":
		return true
	default:
		return false
	}
}
