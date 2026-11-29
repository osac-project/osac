import { Alert, Button, Spinner, Switch } from '@patternfly/react-core';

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
  variant: 'switch' | 'button';
  showLabel?: boolean;
}

const AddOnOperatorPublicationAction = ({
  operator,
  variant,
  showLabel = true,
}: AddOnOperatorPublicationActionProps) => {
  const { t } = useTranslation();
  const { allowed } = usePermissions(PrivateAddOnOperators, 'update');
  const invalidate = useInvalidateServiceQueries();
  const { mutate, isPending, error } = useUpdateResource(PrivateAddOnOperators, {
    onSuccess: () => invalidate(PublicAddOnOperators),
  });
  const published = operator.published === true;
  const name = operator.title || operator.id;
  const actionLabel = published
    ? t('Unpublish {{name}}', { name })
    : t('Publish {{name}}', { name });
  const progressLabel = published ? t('Unpublishing...') : t('Publishing...');

  if (!allowed) {
    return null;
  }

  const update = (nextPublished: boolean) => {
    mutate({
      object: { id: operator.id, published: nextPublished },
      updateMask: { paths: ['published'] },
    });
  };

  return (
    <>
      {variant === 'switch' ? (
        <Switch
          id={'add-on-operator-publication-' + operator.id}
          aria-label={t('Publish {{name}}', { name })}
          label={showLabel ? (published ? t('Published') : t('Unpublished')) : undefined}
          isChecked={published}
          isDisabled={isPending}
          onChange={(_event, checked) => update(checked)}
        />
      ) : (
        <Button
          variant="secondary"
          aria-label={actionLabel}
          isDisabled={isPending}
          onClick={() => update(!published)}
        >
          {isPending ? (
            <span role="status">
              <Spinner size="sm" /> {progressLabel}
            </span>
          ) : published ? (
            t('Unpublish')
          ) : (
            t('Publish')
          )}
        </Button>
      )}
      {variant === 'switch' && isPending && (
        <span role="status">
          <Spinner size="sm" /> {progressLabel}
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
