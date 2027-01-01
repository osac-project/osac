import { describe, expect, expectTypeOf, it } from 'vitest';

import { type CelFilter, cel, escapeCelStringLiteral } from './cel';
import { type ListParams } from './types';

interface ExampleResource {
  id: string;
  metadata?: {
    name: string;
    tenant: string;
  };
  spec?: {
    architecture: number[];
    enabled: boolean;
    guestOsFamily: number;
    replicas: number;
    tags: string[];
  };
}

interface ExampleObjectReference {
  object:
    | { value: { id: string }; case: 'cluster' }
    | { value: { id: string }; case: 'computeInstance' }
    | { case: undefined; value?: undefined };
}

interface ExampleReferencingResource {
  id: string;
  spec?: {
    object?: ExampleObjectReference;
  };
}

describe('cel', () => {
  it('uses type-safe TypeScript paths and emits CEL field names', () => {
    expect(cel<ExampleResource>((filter) => filter.field('metadata.name').equals('worker'))).toBe(
      'this.metadata.name == "worker"',
    );
    expect(cel<ExampleResource>((filter) => filter.field('spec.enabled').equals(true))).toBe(
      'this.spec.enabled == true',
    );
  });

  it('checks whether a resource field is present', () => {
    expect(cel<ExampleResource>((filter) => filter.has('metadata.name'))).toBe(
      'has(this.metadata.name)',
    );
    expect(cel<ExampleResource>((filter) => filter.notHas('metadata.name'))).toBe(
      '!has(this.metadata.name)',
    );
  });

  it('escapes string literals and converts fields to snake_case', () => {
    expect(cel<ExampleResource>((filter) => filter.field('metadata.name').contains('a"b\\c'))).toBe(
      'this.metadata.name.contains("a\\"b\\\\c")',
    );
    expect(
      cel<ExampleResource>((filter) => filter.field('metadata.name').notStartsWith('prod')),
    ).toBe('!this.metadata.name.startsWith("prod")');
    expect(
      cel<ExampleResource>((filter) =>
        filter.field('spec.tags').someEqualsAny(['control-plane', 'gpu']),
      ),
    ).toBe('this.spec.tags.exists(item, item == "control-plane" || item == "gpu")');
    expect(cel<ExampleResource>((filter) => filter.field('spec.guestOsFamily').equals(1))).toBe(
      'this.spec.guest_os_family == 1',
    );
  });

  it('escapes carriage returns and newlines in string literals', () => {
    expect(escapeCelStringLiteral('first\rsecond')).toBe('first\\rsecond');
    expect(escapeCelStringLiteral('first\nsecond')).toBe('first\\nsecond');
    expect(
      cel<ExampleResource>((filter) => filter.field('metadata.name').contains('first\r\nsecond')),
    ).toBe('this.metadata.name.contains("first\\r\\nsecond")');
  });

  it('composes predicates', () => {
    const filter = cel<ExampleResource>((builder) =>
      builder.and(
        builder.field('metadata.tenant').notEquals('shared'),
        builder.or(
          builder.field('spec.replicas').equals(1),
          builder.field('spec.replicas').equals(3),
        ),
      ),
    );

    expect(filter).toBe(
      'this.metadata.tenant != "shared" && (this.spec.replicas == 1 || this.spec.replicas == 3)',
    );
  });

  it('uses Boolean identities for empty operand lists', () => {
    expect(cel<ExampleResource>((filter) => filter.and())).toBeUndefined();
    expect(cel<ExampleResource>((filter) => filter.or())).toBe('false');
    expect(cel<ExampleResource>((filter) => filter.field('spec.tags').someEqualsAny([]))).toBe(
      'false',
    );
    expect(cel<ExampleResource>((filter) => filter.field('spec.tags').someIn([]))).toBe('false');
  });

  it('emits membership expressions for repeated scalar and enum fields', () => {
    expect(cel<ExampleResource>((filter) => filter.field('spec.architecture').valueIn(1))).toBe(
      '1 in this.spec.architecture',
    );
    expect(
      cel<ExampleResource>((filter) => filter.field('spec.tags').someIn(['control-plane', 'gpu'])),
    ).toBe('("control-plane" in this.spec.tags || "gpu" in this.spec.tags)');
    expect(cel<ExampleResource>((filter) => filter.field('spec.architecture').someIn([1, 2]))).toBe(
      '(1 in this.spec.architecture || 2 in this.spec.architecture)',
    );
  });

  it('parenthesizes the membership chain so and-composition cannot regroup it', () => {
    expect(
      cel<ExampleResource>((filter) =>
        filter.and(
          filter.field('metadata.name').contains('fedora'),
          filter.field('spec.architecture').someIn([1, 2]),
        ),
      ),
    ).toBe(
      'this.metadata.name.contains("fedora") && (1 in this.spec.architecture || 2 in this.spec.architecture)',
    );
  });

  it('ignores undefined operands in and/or expressions', () => {
    expect(
      cel<ExampleResource>((filter) =>
        filter.and(undefined, filter.field('id').equals('worker'), undefined),
      ),
    ).toBe('this.id == "worker"');
    expect(
      cel<ExampleResource>((filter) =>
        filter.or(undefined, filter.field('id').equals('worker'), undefined),
      ),
    ).toBe('(this.id == "worker")');
    expect(cel<ExampleResource>((filter) => filter.and(undefined, undefined))).toBeUndefined();
    expect(cel<ExampleResource>((filter) => filter.or(undefined, undefined))).toBe('false');
  });

  it('returns undefined for an empty top-level expression', () => {
    expect(cel<ExampleResource>(() => '')).toBeUndefined();
    expect(cel<ExampleResource>(() => undefined)).toBeUndefined();
    expect(cel<ExampleResource>((filter) => filter.group(filter.and()))).toBeUndefined();
  });

  it('checks field values against the generated resource shape', () => {
    cel<ExampleResource>((filter) => {
      expectTypeOf(filter.field('metadata.name').equals).parameter(0).toEqualTypeOf<string>();
      expectTypeOf(filter.field('spec.replicas').equals).parameter(0).toEqualTypeOf<number>();
      return filter.field('id').equals('id');
    });
  });

  it('does not allow plain strings where a CEL filter is required', () => {
    expectTypeOf<string>().not.toMatchTypeOf<CelFilter<ExampleResource>>();
    expectTypeOf<CelFilter<ExampleResource>>().toMatchTypeOf<string>();
    expectTypeOf<{ filter: string }>().not.toMatchTypeOf<ListParams>();
  });

  it('addresses a oneof arm of an object reference by its case name', () => {
    expect(
      cel<ExampleReferencingResource>((filter) =>
        filter.objectRef('spec.object', 'computeInstance').any(),
      ),
    ).toBe('this.spec.object.compute_instance.id != ""');
    expect(
      cel<ExampleReferencingResource>((filter) =>
        filter.objectRef('spec.object', 'cluster').idEquals('cl-1'),
      ),
    ).toBe('this.spec.object.cluster.id == "cl-1"');
  });

  it('escapes the id literal of an object reference', () => {
    expect(
      cel<ExampleReferencingResource>((filter) =>
        filter.objectRef('spec.object', 'computeInstance').idEquals('a"b\\c'),
      ),
    ).toBe('this.spec.object.compute_instance.id == "a\\"b\\\\c"');
  });

  it('composes object-reference clauses with other predicates', () => {
    expect(
      cel<ExampleReferencingResource>((filter) =>
        filter.and(
          filter.objectRef('spec.object', 'cluster').any(),
          filter.field('id').contains('prod'),
        ),
      ),
    ).toBe('this.spec.object.cluster.id != "" && this.id.contains("prod")');
  });

  it('restricts object-reference arms to the oneof cases of the addressed field', () => {
    cel<ExampleReferencingResource>((filter) => {
      expectTypeOf(filter.objectRef('spec.object', 'cluster').any).returns.toEqualTypeOf<
        CelFilter<ExampleReferencingResource>
      >();
      // @ts-expect-error -- subnet is not an arm of ExampleObjectReference.object
      filter.objectRef('spec.object', 'subnet');
      // @ts-expect-error -- metadata.name is not an object reference
      filter.objectRef('metadata.name', 'cluster');
      return filter.objectRef('spec.object', 'cluster').any();
    });
  });
});
