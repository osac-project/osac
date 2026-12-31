import { type AddOnOperatorInstallState, type Cluster } from '@osac/types';
import type { AddOnOperator } from '@osac/types/private';
import { cel } from '@osac/ui-components/api/cel';

export const operatorFleetFilter = (operator: AddOnOperator, state?: AddOnOperatorInstallState) =>
  cel<Cluster>((filter) => {
    const references = filter.field('spec.addOnOperators.items');
    const selected = references.some((ref) => ref.field('id').equals(operator.id), 'ref');

    if (state === undefined) {
      return selected;
    }

    const name = operator.metadata?.name ?? '';
    return filter.and(
      references.some(
        (ref) => ref.and(ref.field('id').equals(operator.id), ref.field('name').equals(name)),
        'ref',
      ),
      filter.not(
        references.some(
          (ref) => ref.and(ref.field('name').equals(name), ref.field('id').notEquals(operator.id)),
          'other',
        ),
      ),
      filter
        .field('status.addOnOperators')
        .some(
          (status) =>
            status.and(status.field('name').equals(name), status.field('state').equals(state)),
          'status',
        ),
    );
  });
