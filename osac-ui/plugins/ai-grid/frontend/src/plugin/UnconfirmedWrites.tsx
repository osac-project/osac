import { useState } from 'react';
import { Alert, AlertActionLink, Button, Modal, ModalBody, ModalFooter, ModalHeader } from '@patternfly/react-core';
import { useBackgroundWrites, type VerifiedOutcome } from '../notifications/useBackgroundWrites';
import { groupForWrite, type ApiRouting } from './apiRouting';

const UnconfirmedWrites = ({ routing }: { routing: ApiRouting }) => {
  const { unconfirmedWrites, recheckUnconfirmedWrite, recordVerifiedOutcome } = useBackgroundWrites();
  const [selectedKey, setSelectedKey] = useState<string>();
  const selected = unconfirmedWrites.find(({ key }) => key === selectedKey);
  const close = () => setSelectedKey(undefined);
  const record = (outcome: VerifiedOutcome) => {
    if (selected && recordVerifiedOutcome(selected.key, outcome)) close();
  };

  return (
    <>
      {unconfirmedWrites.map(({ key, name, subject, origin }) => {
        const group = groupForWrite[subject];
        const paused = routing.writesPaused.includes(group);
        return (
          <Alert
            key={key}
            isInline
            variant="warning"
            title={`Unconfirmed ${subject} operation for ${name}`}
            actionLinks={
              <>
                {(origin === 'provider' || subject !== 'cluster') && (
                  <AlertActionLink onClick={() => recheckUnconfirmedWrite(key)}>
                    {origin === 'provider' ? 'Recheck at provider' : 'Recheck at Fulfillment'}
                  </AlertActionLink>
                )}
                {paused && (
                  <AlertActionLink onClick={() => setSelectedKey(key)}>Record verified outcome</AlertActionLink>
                )}
              </>
            }
          >
            Writes to {group} are held until the operation is reconciled at the {origin} service.
            {!paused && ' Pause the resource group in API routing to record an independently verified outcome.'}
          </Alert>
        );
      })}
      {selected && (
        <Modal isOpen variant="medium" aria-label="Record verified outcome" onClose={close}>
          <ModalHeader title="Record verified outcome" />
          <ModalBody>
            <p>
              Verify the {selected.op} of {selected.subject} {selected.id} at the {selected.origin} service. It was
              submitted at {new Date(selected.since).toLocaleString()}
              {selected.version === undefined ? '.' : ` using version ${selected.version}.`}
            </p>
            <p>
              Check the service’s authoritative operation history and confirm that processing has ended before recording
              the outcome. An unchanged or missing object alone cannot establish that a write has finished.
            </p>
            {!routing.writesPaused.includes(groupForWrite[selected.subject]) && (
              <Alert isInline variant="warning" title="Pause the resource group to record the outcome" />
            )}
          </ModalBody>
          <ModalFooter>
            <Button
              isDisabled={!routing.writesPaused.includes(groupForWrite[selected.subject])}
              onClick={() => record('applied')}
            >
              Verified applied
            </Button>
            <Button
              variant="secondary"
              isDisabled={!routing.writesPaused.includes(groupForWrite[selected.subject])}
              onClick={() => record('not-applied')}
            >
              Verified not applied
            </Button>
            <Button variant="link" onClick={close}>
              Cancel
            </Button>
          </ModalFooter>
        </Modal>
      )}
    </>
  );
};

export default UnconfirmedWrites;
