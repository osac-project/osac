import type { CatalogPricingInput } from '@osac/types/private';

export interface CatalogPricingInputItemGroup {
  key: string;
  service: string;
  catalogItem?: CatalogPricingInput['catalogItems'][number];
  dimensions: {
    dimension: string;
    values: Pick<CatalogPricingInput, 'value' | 'acceptsAnyValue'>[];
  }[];
}

interface CatalogPricingInputItemGroupDraft {
  key: string;
  service: string;
  catalogItem?: CatalogPricingInput['catalogItems'][number];
  dimensions: Map<string, Map<string, Pick<CatalogPricingInput, 'value' | 'acceptsAnyValue'>>>;
}

const catalogPricingInputItemGroupKey = (
  service: string,
  item?: CatalogPricingInput['catalogItems'][number],
): string =>
  JSON.stringify(
    item
      ? [service, item.id ? ['id', item.id] : ['name', item.name, item.title]]
      : [service, 'no-catalog-item'],
  );

export const groupCatalogPricingInputsByItem = (
  inputs: readonly CatalogPricingInput[],
): CatalogPricingInputItemGroup[] => {
  const groups = new Map<string, CatalogPricingInputItemGroupDraft>();

  inputs.forEach((input) => {
    const catalogItems = input.catalogItems.length > 0 ? input.catalogItems : [undefined];
    catalogItems.forEach((catalogItem) => {
      const key = catalogPricingInputItemGroupKey(input.service, catalogItem);
      let group = groups.get(key);
      if (!group) {
        group = {
          key,
          service: input.service,
          catalogItem,
          dimensions: new Map(),
        };
        groups.set(key, group);
      }

      let values = group.dimensions.get(input.dimension);
      if (!values) {
        values = new Map();
        group.dimensions.set(input.dimension, values);
      }

      const inputValue = { value: input.value, acceptsAnyValue: input.acceptsAnyValue };
      values.set(JSON.stringify([input.value, input.acceptsAnyValue]), inputValue);
    });
  });

  return [...groups.values()]
    .map(({ dimensions, ...group }) => ({
      ...group,
      dimensions: [...dimensions.entries()]
        .map(([dimension, values]) => ({ dimension, values: [...values.values()] }))
        .sort((left, right) => left.dimension.localeCompare(right.dimension)),
    }))
    .sort((left, right) => {
      const leftName = left.catalogItem?.title || left.catalogItem?.name || '';
      const rightName = right.catalogItem?.title || right.catalogItem?.name || '';
      return leftName.localeCompare(rightName) || left.service.localeCompare(right.service);
    });
};

export const catalogItemPath = (service: string, id: string): string | undefined => {
  if (service === 'compute_instance') {
    return `/catalog/vms/${id}`;
  }
  if (service === 'cluster') {
    return `/catalog/clusters/${id}`;
  }
  return undefined;
};

export const findCatalogItemId = (
  inputs: readonly CatalogPricingInput[],
  service: string,
  name: string,
): string | undefined => {
  const ids = new Set(
    inputs
      .filter((input) => input.service === service)
      .flatMap((input) => input.catalogItems)
      .filter((item) => item.name === name && item.id.length > 0)
      .map((item) => item.id),
  );

  return ids.size === 1 ? ids.values().next().value : undefined;
};
