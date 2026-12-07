/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package servers

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/osac-project/osac/fulfillment-service/internal/database"
)

// quotaTypeLookup resolves the types a request references, from the database, in the request's
// transaction. It implements quota.TypeLookup, which has no error return: a database failure is
// remembered in failure, and the caller fails the request with an internal error instead of
// mistaking it for a missing type. A reference's tenant scopes ID and name lookups; its project
// scopes name lookups. An ID is unique within its tenant, so a project selector does not change
// its target. A name-only reference without a tenant falls back to the resource's tenant or the
// shared tenant.
type quotaTypeLookup struct {
	ctx      context.Context
	tenant   string
	enforcer *quotaEnforcer
	failure  error
}

// Type returns the message of the type the reference points at, or nil when no type of the kind
// carries it. IDs win over names, and project only scopes name lookups, matching reference
// validation and the public API contract.
func (l *quotaTypeLookup) Type(kind, id, refName, refTenant, refProject string) protoreflect.Message {
	message, table := l.enforcer.kindMessage[kind], l.enforcer.kindTables[kind]
	if message == "" || table == "" {
		return nil
	}
	tx, err := database.TxFromContext(l.ctx)
	if err != nil {
		l.failure = err
		return nil
	}
	var data []byte
	var resolvedName string
	err = tx.QueryRow(l.ctx, fmt.Sprintf(
		`select data, name from %s
		where case when $1 <> '' then id = $1 else name = $2 end
			and case
				when $4 <> '' then tenant = $4 and ($1 <> '' or project::text = coalesce($5, ''))
				else tenant = $3 or tenant = 'shared'
			end
		order by (tenant = $3) desc, project::text limit 1`, table), id, refName, l.tenant, refTenant, refProject,
	).Scan(&data, &resolvedName)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		l.failure = err
		return nil
	}
	descriptor, err := protoregistry.GlobalFiles.FindDescriptorByName(message)
	if err != nil {
		l.failure = err
		return nil
	}
	result := dynamicpb.NewMessage(descriptor.(protoreflect.MessageDescriptor))
	if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(data, result); err != nil {
		l.failure = err
		return nil
	}
	// The name lives in a column, not in the data document, so put it back before the price
	// reads it: a type's own dimension names itself, such as
	// bare_metal.instances.{metadata.name}. The column's value, not the key, is the name:
	// the key can be the reference's id.
	metadata := result.Descriptor().Fields().ByName("metadata")
	nameField := metadata.Message().Fields().ByName("name")
	result.Mutable(metadata).Message().Set(nameField, protoreflect.ValueOfString(resolvedName))
	return result
}
