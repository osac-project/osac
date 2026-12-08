// Ported from krisv/ai-grid-cloud-provider-poc src/app/hooks/useDeleteSubscription.ts and
// src/app/pages/subscriptions/DeleteSubscriptionModal.tsx at 62319b8.
// Adapted from opendatahub-io/odh-dashboard
// packages/maas/frontend/src/app/pages/subscriptions/DeleteSubscriptionModal.tsx
// upstream commit: 8051fbbea117457b4da4074fb2856b732e6677a4
// In the shape of the console's other deletes (useDeleteModel, useDeleteOrganization), over
// Subscriptions/Delete.
import { useState } from 'react';
import { Stack, StackItem } from '@patternfly/react-core';

import { toServiceError } from '../../../api/connect/errors';
import { DeleteModal } from '../../../components/DeleteModal';
import type { Subscription } from '../../../gen/ai_grid/v1/subscription_type_pb';
import { displayNameOf } from '../../models/modelView';
import { useSubscriptionWrites } from '../useSubscriptions';

const deleteErrorOf = (err: unknown) => {
  const error = toServiceError(err);
  if (error.isNotImplemented) {
    return new Error('Deleting subscriptions is not available on this AI grid backend.');
  }
  // Aborted: the version sent is not the stored one (gitDelete, internal/servers/subscriptions_git.go).
  if (error.isConflict) {
    return new Error(
      'This subscription was changed after this dialog opened. The latest version is now shown. Review it and try again.',
    );
  }
  return error;
};

/**
 * Deleting a subscription, the same from its list row and its page: returns `confirmDelete`, which
 * opens the typed-name confirmation, and the dialog to render.
 */
export const useDeleteSubscription = ({
  onDeleted,
}: {
  /** Runs once the delete is sent; the notification center says how it went. */
  onDeleted: () => void;
}): [(subscription: Subscription) => void, React.ReactNode] => {
  const { deleteSubscription, reload } = useSubscriptionWrites();
  const [selected, setSelected] = useState<Subscription>();
  const [deleting, setDeleting] = useState(false);
  const [error, setError] = useState<Error>();
  const [reloadError, setReloadError] = useState<Error>();

  const confirmDelete = (subscription: Subscription) => {
    setSelected(subscription);
    setError(undefined);
    setReloadError(undefined);
  };

  const remove = async () => {
    if (!selected || deleting) {
      return;
    }
    setDeleting(true);
    setError(undefined);
    setReloadError(undefined);
    // After a failed delete the dialog loads the subscription again, so a retry sends the version
    // the backend has now (as a model's delete does) while the typed name stays. The dialog stays
    // busy until that reload is in, so a retry never sends the old version.
    try {
      await deleteSubscription(selected);
      setSelected(undefined);
      onDeleted();
    } catch (err) {
      setError(deleteErrorOf(err));
      try {
        const current = await reload(selected.id);
        if (current) {
          setSelected(current);
        }
      } catch (reloadErr) {
        setReloadError(toServiceError(reloadErr));
      }
    } finally {
      setDeleting(false);
    }
  };

  const name = selected && displayNameOf(selected);
  const dialog = selected && name && (
    <DeleteModal
      title="Delete subscription?"
      onClose={() => {
        if (!deleting) {
          setSelected(undefined);
          setError(undefined);
        }
      }}
      deleting={deleting}
      onDelete={() => void remove()}
      deleteName={name}
      error={error}
      reloadError={reloadError}
      testId="delete-subscription-modal"
    >
      <Stack hasGutter>
        <StackItem data-testid="delete-modal-confirmation-message">
          The subscription <strong>{name}</strong> and the authorization policy created with it will
          be deleted.
        </StackItem>
      </Stack>
    </DeleteModal>
  );

  return [confirmDelete, dialog];
};
