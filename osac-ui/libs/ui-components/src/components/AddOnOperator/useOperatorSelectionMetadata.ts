import { toJsonString } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
// eslint-disable-next-line no-restricted-imports -- Dependency lookup needs a single cached query spanning multiple API reads.
import { useQuery } from '@tanstack/react-query';

import { type AddOnOperator, AddOnOperatorSchema, AddOnOperators } from '@osac/types';

import { useApiFetch } from '../../api/api-context';
import { cel } from '../../api/cel';

/** Resolves only the visible choices, selected references, and their dependencies. */
export const useOperatorSelectionMetadata = (
  page: AddOnOperator[],
  selectedIds: string[],
  enabled: boolean,
) => {
  const client = useApiFetch(AddOnOperators);
  const seedIds = [...new Set([...page.map((operator) => operator.id), ...selectedIds])].sort();
  const pageSnapshot = page.map((operator) => toJsonString(AddOnOperatorSchema, operator));

  return useQuery({
    queryKey: [AddOnOperators.typeName, 'selection-metadata', seedIds, pageSnapshot],
    queryFn: async ({ signal }) => {
      const operators = new Map(page.map((operator) => [operator.id, operator]));
      const missing = new Set<string>();
      const getById = async (id: string) => {
        if (!id || operators.has(id) || missing.has(id)) {
          return operators.get(id);
        }
        try {
          const response = await client.get({ id }, { signal });
          if (response.object) {
            operators.set(response.object.id, response.object);
            return response.object;
          }
        } catch (error) {
          if (ConnectError.from(error).code !== Code.NotFound) {
            throw error;
          }
        }
        missing.add(id);
        return undefined;
      };
      const getByLocalName = async (owner: AddOnOperator, name: string) => {
        const filter = cel<AddOnOperator>((builder) =>
          builder.and(
            builder.field('metadata.name').equals(name),
            builder.field('metadata.tenant').equals(owner.metadata?.tenant ?? ''),
            builder.field('metadata.project').equals(owner.metadata?.project ?? ''),
          ),
        );
        const response = await client.list({ filter, limit: 100 }, { signal });
        const matches = response.items.filter(
          (operator) =>
            operator.metadata?.name === name &&
            operator.metadata?.tenant === owner.metadata?.tenant &&
            operator.metadata?.project === owner.metadata?.project,
        );
        return response.total === response.items.length && matches.length === 1
          ? matches[0]
          : undefined;
      };

      await Promise.all(selectedIds.map(getById));
      const queue = [...operators.values()];
      const queuedIds = new Set(queue.map((operator) => operator.id));
      for (let index = 0; index < queue.length; index += 1) {
        const owner = queue[index];
        const dependencies = await Promise.all(
          owner.dependencies.map(async (reference) => {
            if (reference.id) {
              return getById(reference.id);
            }
            return reference.name ? getByLocalName(owner, reference.name) : undefined;
          }),
        );
        dependencies.forEach((dependency) => {
          if (dependency && !queuedIds.has(dependency.id)) {
            operators.set(dependency.id, dependency);
            queuedIds.add(dependency.id);
            queue.push(dependency);
          }
        });
      }
      return [...operators.values()];
    },
    enabled,
  });
};
