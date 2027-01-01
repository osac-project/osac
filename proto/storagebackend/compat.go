/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package storagebackend

import (
	"google.golang.org/protobuf/encoding/protowire"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// ProviderCSPManaged is the StorageBackend provider key for externally managed storage.
const ProviderCSPManaged = "csp-managed"

const retiredOwnershipFieldNumber = 5

// HasRetiredOwnershipField detects a legacy sender so a backend carrying the
// reserved ownership tag cannot fall through to OSAC-managed provisioning.
func HasRetiredOwnershipField(spec *privatev1.StorageBackendSpec) bool {
	for raw := spec.ProtoReflect().GetUnknown(); len(raw) > 0; {
		number, _, size := protowire.ConsumeField(raw)
		if size < 0 || number == retiredOwnershipFieldNumber {
			return true
		}
		raw = raw[size:]
	}
	return false
}

// StripRetiredOwnershipField removes the legacy wire tag and reports its boolean
// value. Watch uses this to normalize messages written by older publishers.
func StripRetiredOwnershipField(spec *privatev1.StorageBackendSpec) bool {
	if !HasRetiredOwnershipField(spec) {
		return false
	}
	message := spec.ProtoReflect()
	raw := message.GetUnknown()
	otherFields := make([]byte, 0, len(raw))
	var externallyManaged bool
	for len(raw) > 0 {
		number, wireType, size := protowire.ConsumeField(raw)
		if size < 0 {
			// Watch passes decoded events. Leave malformed bytes intact for legacy-field checks.
			return false
		}
		if number != retiredOwnershipFieldNumber {
			otherFields = append(otherFields, raw[:size]...)
		} else if wireType == protowire.VarintType {
			_, _, tagSize := protowire.ConsumeTag(raw)
			value, _ := protowire.ConsumeVarint(raw[tagSize:size])
			externallyManaged = value != 0
		}
		raw = raw[size:]
	}
	message.SetUnknown(otherFields)
	return externallyManaged
}
