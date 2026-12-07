import type { CatalogPricingInput } from '@osac/types/private';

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
