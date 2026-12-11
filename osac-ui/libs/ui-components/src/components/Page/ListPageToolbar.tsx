import { Button, Stack, StackItem } from '@patternfly/react-core';

import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

type ListPageToolbar = {
  isFiltered?: boolean;
  onClearAllFilters?: () => void;
};

const ListPageToolbar = ({
  isFiltered,
  onClearAllFilters,
  children,
}: React.PropsWithChildren<ListPageToolbar>) => {
  const { t } = useTranslation();

  return (
    <Stack>
      <StackItem>{children}</StackItem>
      {isFiltered && onClearAllFilters ? (
        <StackItem>
          <Button variant="link" isInline onClick={onClearAllFilters}>
            {t('Clear all filters')}
          </Button>
        </StackItem>
      ) : null}
    </Stack>
  );
};

export default ListPageToolbar;
