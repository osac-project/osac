import { useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { Button, Flex, Tooltip } from '@patternfly/react-core';
import PencilAltIcon from '@patternfly/react-icons/dist/esm/icons/pencil-alt-icon';

import { Secret } from '@osac/types';
import DeleteResourceButton from '@osac/ui-components/components/Resource/DeleteResourceButton';

import { useTranslation } from '../../../hooks/useTranslation';
import SecretDeleteModal from '../SecretDeleteModal';
import { getSecretEditDisabledReason } from '../utils';

interface SecretDetailsActionButtonsProps {
  secret: Secret;
}

const SecretDetailsActionButtons = ({ secret }: SecretDetailsActionButtonsProps) => {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const [deleteOpen, setDeleteOpen] = useState(false);
  const disabledReason = getSecretEditDisabledReason(t, secret.type);
  const editButton = (
    <Button
      variant="secondary"
      icon={<PencilAltIcon />}
      isAriaDisabled={!!disabledReason}
      onClick={() => navigate(`/secrets/${secret.id}/edit`)}
    >
      {t('Edit')}
    </Button>
  );

  return (
    <>
      {deleteOpen && (
        <SecretDeleteModal
          secret={secret}
          onClose={() => setDeleteOpen(false)}
          onSuccess={() => navigate('/secrets', { replace: true })}
        />
      )}
      <Flex
        justifyContent={{ default: 'justifyContentFlexEnd' }}
        spaceItems={{ default: 'spaceItemsSm' }}
        flexWrap={{ default: 'wrap' }}
      >
        {disabledReason ? <Tooltip content={disabledReason}>{editButton}</Tooltip> : editButton}
        <DeleteResourceButton showIcon onClick={() => setDeleteOpen(true)} />
      </Flex>
    </>
  );
};

export default SecretDetailsActionButtons;
