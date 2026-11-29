import { useState } from 'react';
import {
  Alert,
  Dropdown,
  DropdownItem,
  DropdownList,
  MenuToggle,
  Spinner,
  Switch,
} from '@patternfly/react-core';
import { EllipsisVIcon } from '@patternfly/react-icons/dist/esm/icons/ellipsis-v-icon';

import { AddOnOperators as PublicAddOnOperators } from '@osac/types';
import {
  type AddOnOperator as PrivateAddOnOperator,
  AddOnOperators as PrivateAddOnOperators,
} from '@osac/types/private';
import {
  useInvalidateServiceQueries,
  useUpdateResource,
} from '@osac/ui-components/api/use-resource';
import { usePermissions } from '@osac/ui-components/hooks/use-permissions';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

interface AddOnOperatorPublicationActionProps {
  operator: PrivateAddOnOperator;
  variant: 'switch' | 'menu';
}

const AddOnOperatorPublicationAction = ({
  operator,
  variant,
}: AddOnOperatorPublicationActionProps) => {
  const { t } = useTranslation();
  const { allowed } = usePermissions(PrivateAddOnOperators, 'update');
  const invalidate = useInvalidateServiceQueries();
  const { mutate, isPending, error } = useUpdateResource(PrivateAddOnOperators, {
    onSuccess: () => invalidate(PublicAddOnOperators),
  });
  const [open, setOpen] = useState(false);
  const published = operator.published === true;
  const name = operator.title || operator.id;
  const actionLabel = published
    ? t('Unpublish {{name}}', { name })
    : t('Publish {{name}}', { name });

  if (!allowed) {
    return null;
  }

  const update = (nextPublished: boolean) => {
    mutate({
      object: { id: operator.id, published: nextPublished },
      updateMask: { paths: ['published'] },
    });
    setOpen(false);
  };

  return (
    <>
      {variant === 'switch' ? (
        <Switch
          id={'add-on-operator-publication-' + operator.id}
          aria-label={t('Publish {{name}}', { name })}
          label={published ? t('Published') : t('Unpublished')}
          isChecked={published}
          isDisabled={isPending}
          onChange={(_event, checked) => update(checked)}
        />
      ) : (
        <Dropdown
          isOpen={open}
          onOpenChange={setOpen}
          toggle={(ref) => (
            <MenuToggle
              ref={ref}
              variant="plain"
              isDisabled={isPending}
              onClick={() => setOpen((value) => !value)}
              aria-label={t('Actions for {{name}}', { name })}
            >
              <EllipsisVIcon />
            </MenuToggle>
          )}
        >
          <DropdownList>
            <DropdownItem onClick={() => update(!published)}>{actionLabel}</DropdownItem>
          </DropdownList>
        </Dropdown>
      )}
      {isPending && (
        <span role="status">
          <Spinner size="sm" /> {published ? t('Unpublishing...') : t('Publishing...')}
        </span>
      )}
      {error && (
        <div role="alert">
          <Alert variant="danger" title={t('Could not update publication')} isInline>
            {getErrorMessage(error)}
          </Alert>
        </div>
      )}
    </>
  );
};

export default AddOnOperatorPublicationAction;
