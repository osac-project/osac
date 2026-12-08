import { useState } from 'react';
import { Flex, Modal, ModalBody, NotificationBadge, PageSection } from '@patternfly/react-core';

import { NotificationDrawerPanel } from '../notifications/NotificationDrawerPanel';
import { NotificationToasts } from '../notifications/NotificationToasts';
import { useNotifications } from '../notifications/useNotifications';

export const PluginNotifications = ({ showTrigger }: { showTrigger: boolean }) => {
  const [open, setOpen] = useState(false);
  const { unreadCount } = useNotifications();
  const close = () => setOpen(false);

  return (
    <>
      {showTrigger && (
        <PageSection padding={{ default: 'noPadding' }}>
          <Flex justifyContent={{ default: 'justifyContentFlexEnd' }}>
            <NotificationBadge
              aria-label="AI grid notifications"
              aria-haspopup="dialog"
              variant={unreadCount ? 'unread' : 'read'}
              count={unreadCount || undefined}
              onClick={() => setOpen(true)}
            />
          </Flex>
        </PageSection>
      )}
      <NotificationToasts onViewAll={() => setOpen(true)} />
      <Modal isOpen={open} variant="medium" aria-label="AI grid notifications" onClose={close}>
        <ModalBody>
          <NotificationDrawerPanel onClose={close} />
        </ModalBody>
      </Modal>
    </>
  );
};
