export type DiskImageListFilterableItem = {
  metadata?: { name?: string; tenant?: string };
  spec?: { guestOsFamily?: number; architecture?: number[]; lifecycle?: number };
};

interface DiskImageListFilterTerms {
  search?: string;
  guestOsFamily?: number;
  architectures?: number[];
  globalScope?: boolean;
  lifecycles?: number[];
  excludedLifecycle?: number;
}

const unescapeCelStringLiteral = (value: string): string =>
  value.replaceAll('\\"', '"').replaceAll('\\\\', '\\');

const diskImageFilterTermsFromCel = (filter: string | undefined): DiskImageListFilterTerms => {
  if (!filter) {
    return {};
  }

  const searchMatch = filter.match(/this\.metadata\.name\.contains\("((?:\\.|[^"\\])*)"\)/);
  // Predicates are parsed outside quoted literals: search text is quoted, so
  // predicate-shaped names must match literally without adding filters.
  const withoutSearchClauses = filter.replace(
    /this\.metadata\.name\.contains\("(?:\\.|[^"\\])*"\)/g,
    '',
  );
  const withoutLiterals = withoutSearchClauses.replace(/"(?:\\.|[^"\\])*"/g, '');
  const guestOsMatch = withoutLiterals.match(/this\.spec\.guest_os_family == (\d+)/);
  const architectures = [...withoutLiterals.matchAll(/(\d+) in this\.spec\.architecture/g)].map(
    (match) => Number(match[1]),
  );
  const scopeMatch = withoutSearchClauses.match(
    /this\.metadata\.tenant (==|!=) "((?:\\.|[^"\\])*)"/,
  );
  const lifecycles = [...withoutLiterals.matchAll(/this\.spec\.lifecycle == (\d+)/g)].map((match) =>
    Number(match[1]),
  );
  const excludedMatch = withoutLiterals.match(/this\.spec\.lifecycle != (\d+)/);

  return {
    ...(searchMatch ? { search: unescapeCelStringLiteral(searchMatch[1]) } : {}),
    ...(guestOsMatch ? { guestOsFamily: Number(guestOsMatch[1]) } : {}),
    ...(architectures.length ? { architectures } : {}),
    ...(scopeMatch
      ? {
          globalScope:
            scopeMatch[1] === '==' && unescapeCelStringLiteral(scopeMatch[2]) === 'shared',
        }
      : {}),
    ...(lifecycles.length ? { lifecycles } : {}),
    ...(excludedMatch ? { excludedLifecycle: Number(excludedMatch[1]) } : {}),
  };
};

const diskImageMatchesFilterTerms = (
  item: DiskImageListFilterableItem,
  terms: DiskImageListFilterTerms,
): boolean => {
  const search = terms.search;
  if (search && !item.metadata?.name?.includes(search)) {
    return false;
  }

  if (terms.guestOsFamily !== undefined && item.spec?.guestOsFamily !== terms.guestOsFamily) {
    return false;
  }

  if (terms.architectures?.length) {
    const architectures = item.spec?.architecture ?? [];
    if (!terms.architectures.some((value) => architectures.includes(value))) {
      return false;
    }
  }

  if (
    terms.globalScope !== undefined &&
    (item.metadata?.tenant === 'shared') !== terms.globalScope
  ) {
    return false;
  }

  const lifecycle = item.spec?.lifecycle;
  if (
    terms.lifecycles?.length &&
    (lifecycle === undefined || !terms.lifecycles.includes(lifecycle))
  ) {
    return false;
  }

  if (terms.excludedLifecycle !== undefined && lifecycle === terms.excludedLifecycle) {
    return false;
  }

  return true;
};

export const diskImageMatchesListFilter = (
  item: DiskImageListFilterableItem,
  filter: string | undefined,
): boolean => diskImageMatchesFilterTerms(item, diskImageFilterTermsFromCel(filter));
