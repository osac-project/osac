import { Modal, ModalBody, ModalHeader } from '@patternfly/react-core';

import type { ExternalIP } from '@osac/types';

import { getExternalIpValues } from './CreatePage/values';
import ExternalIpCreateForm from './ExternalIpCreateForm';
import { useTranslation } from '../../hooks/useTranslation';

export interface ExternalIpCreateModalProps {
  /** Project of the selected virtual network; the field is read-only. */
  project: string;
  onCreated: (externalIp: ExternalIP) => void;
  onClose: () => void;
}

/**
 * Inline External IP creation over the NAT gateway form. The project comes
 * from the selected virtual network and stays read-only; each opening starts
 * fresh and Cancel returns focus to the picker (the parent owns the focus
 * target).
 */
const ExternalIpCreateModal = ({ project, onCreated, onClose }: ExternalIpCreateModalProps) => {
  const { t } = useTranslation();

  return (
    <Modal
      variant="small"
      isOpen
      onClose={onClose}
      aria-labelledby="create-external-ip-modal-title"
    >
      <ModalHeader title={t('Create external IP')} labelId="create-external-ip-modal-title" />
      <ModalBody>
        <ExternalIpCreateForm
          project={project}
          initialValues={{
            ...getExternalIpValues(),
            metadata: { name: '', project },
          }}
          poolFieldId="create-external-ip-modal-pool"
          onCreated={onCreated}
          onCancel={onClose}
        />
      </ModalBody>
    </Modal>
  );
};

export default ExternalIpCreateModal;
