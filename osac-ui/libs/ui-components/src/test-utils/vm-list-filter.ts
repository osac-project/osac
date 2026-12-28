export type VmListFilterableItem = {
  id?: string;
  metadata?: { name?: string };
  spec?: { instanceType?: { name?: string }; diskImage?: { name?: string } };
  status?: { state?: number };
};

interface VmListFilterTerms {
  search?: string;
  powerStates?: number[];
  instanceTypes?: string[];
  diskImages?: string[];
}

const unescapeCelStringLiteral = (value: string): string =>
  value.replaceAll('\\"', '"').replaceAll('\\\\', '\\');

const quotedList = (values: string): string[] =>
  [...values.matchAll(/"((?:\\.|[^"\\])*)"/g)].map((match) => unescapeCelStringLiteral(match[1]));

const vmFilterTermsFromCel = (filter: string | undefined): VmListFilterTerms => {
  if (!filter) {
    return {};
  }

  const searchMatch = filter.match(/this\.metadata\.name\.contains\("((?:\\.|[^"\\])*)"\)/);
  // Predicates are parsed outside quoted literals: search text is quoted, so
  // predicate-shaped names must match literally without adding filters, and
  // quoted names may contain the ] that ends an in-list capture.
  const withoutSearchClauses = filter.replace(
    /this\.(?:metadata\.name|id)\.contains\("(?:\\.|[^"\\])*"\)/g,
    '',
  );
  const withoutLiterals = withoutSearchClauses.replace(/"(?:\\.|[^"\\])*"/g, '');
  const powerStatesMatch = withoutLiterals.match(/this\.status\.state in \[([^\]]*)\]/);
  const instanceTypesMatch = withoutSearchClauses.match(
    /this\.spec\.instance_type\.name in \[((?:"(?:\\.|[^"\\])*"|[^"\]])*)\]/,
  );
  const diskImagesMatch = withoutSearchClauses.match(
    /this\.spec\.disk_image\.name in \[((?:"(?:\\.|[^"\\])*"|[^"\]])*)\]/,
  );

  return {
    ...(searchMatch ? { search: unescapeCelStringLiteral(searchMatch[1]) } : {}),
    ...(powerStatesMatch
      ? {
          powerStates: [...powerStatesMatch[1].matchAll(/\d+/g)].map((match) => Number(match[0])),
        }
      : {}),
    ...(instanceTypesMatch ? { instanceTypes: quotedList(instanceTypesMatch[1]) } : {}),
    ...(diskImagesMatch ? { diskImages: quotedList(diskImagesMatch[1]) } : {}),
  };
};

const vmMatchesFilterTerms = (vm: VmListFilterableItem, terms: VmListFilterTerms): boolean => {
  const search = terms.search;
  if (search && ![vm.metadata?.name, vm.id].some((value) => value?.includes(search))) {
    return false;
  }

  const state = vm.status?.state;
  if (terms.powerStates?.length && (state === undefined || !terms.powerStates.includes(state))) {
    return false;
  }

  const instanceTypeName = vm.spec?.instanceType?.name;
  if (
    terms.instanceTypes?.length &&
    (instanceTypeName === undefined || !terms.instanceTypes.includes(instanceTypeName))
  ) {
    return false;
  }

  const diskImageName = vm.spec?.diskImage?.name;
  if (
    terms.diskImages?.length &&
    (diskImageName === undefined || !terms.diskImages.includes(diskImageName))
  ) {
    return false;
  }

  return true;
};

export const vmMatchesListFilter = (
  vm: VmListFilterableItem,
  filter: string | undefined,
): boolean => vmMatchesFilterTerms(vm, vmFilterTermsFromCel(filter));
