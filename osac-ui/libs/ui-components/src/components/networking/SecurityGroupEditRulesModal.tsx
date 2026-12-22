import { useMemo } from 'react';
import {
  Alert,
  Button,
  Modal,
  ModalBody,
  ModalFooter,
  ModalHeader,
  Stack,
  StackItem,
} from '@patternfly/react-core';
import { Formik } from 'formik';

import { type SecurityGroup, SecurityGroups } from '@osac/types';

import { SecurityGroupRuleSections } from './SecurityGroupRuleSections';
import {
  type SecurityGroupRulesFormValues,
  buildRulesValidationSchema,
  formValuesToRules,
  rulesToFormValues,
} from './securityGroupRuleUtils';
import { useUpdateResource } from '../../api/use-resource';
import { useTranslation } from '../../hooks/useTranslation';
import { getErrorMessage } from '../../utils/error';
import OsacForm from '../Form/OsacForm';

interface SecurityGroupEditRulesModalProps {
  securityGroup: SecurityGroup;
  onClose: () => void;
  onSaved?: () => void;
}

const TITLE_ID = 'security-group-edit-rules-title';

const SecurityGroupEditRulesModal = ({
  securityGroup,
  onClose,
  onSaved,
}: SecurityGroupEditRulesModalProps) => {
  const { t } = useTranslation();
  const updateSecurityGroup = useUpdateResource(SecurityGroups);

  const validationSchema = useMemo(() => buildRulesValidationSchema(t), [t]);

  const initialValues: SecurityGroupRulesFormValues = {
    ingress: rulesToFormValues(securityGroup.spec?.ingress),
    egress: rulesToFormValues(securityGroup.spec?.egress),
  };

  const updateErrorMessage = updateSecurityGroup.error
    ? getErrorMessage(updateSecurityGroup.error)
    : undefined;

  return (
    <Formik<SecurityGroupRulesFormValues>
      initialValues={initialValues}
      validationSchema={validationSchema}
      validateOnMount
      onSubmit={async (values) => {
        try {
          await updateSecurityGroup.mutateAsync({
            object: {
              id: securityGroup.id,
              spec: {
                ingress: formValuesToRules(values.ingress),
                egress: formValuesToRules(values.egress),
              },
            },
          });
        } catch {
          // The mutation error renders inside the modal; keep the edited rows.
          return;
        }
        onSaved?.();
        onClose();
      }}
    >
      {({ submitForm, isSubmitting, isValid }) => (
        <Modal
          variant="large"
          isOpen
          onClose={isSubmitting ? undefined : onClose}
          aria-labelledby={TITLE_ID}
        >
          <ModalHeader
            title={t('Edit rules')}
            labelId={TITLE_ID}
            description={t('Saving overwrites all inbound and outbound rules.')}
          />
          <ModalBody>
            <Stack hasGutter>
              <StackItem>
                {/* A disabled fieldset freezes every rule control while a save is in
                    flight, so the in-flight request cannot diverge from the editor.
                    The style resets the fieldset's default border and spacing so the
                    form renders as if unwrapped. */}
                <fieldset
                  disabled={isSubmitting || updateSecurityGroup.isPending}
                  style={{ border: 0, margin: 0, padding: 0, minWidth: 0 }}
                >
                  <OsacForm>
                    <SecurityGroupRuleSections />
                  </OsacForm>
                </fieldset>
              </StackItem>
              {!!updateErrorMessage && (
                <StackItem>
                  <Alert variant="danger" isInline title={t('Failed to save rules')}>
                    {updateErrorMessage}
                  </Alert>
                </StackItem>
              )}
            </Stack>
          </ModalBody>
          <ModalFooter>
            <Button
              variant="primary"
              onClick={() => void submitForm()}
              isDisabled={isSubmitting || updateSecurityGroup.isPending || !isValid}
              isLoading={isSubmitting || updateSecurityGroup.isPending}
            >
              {t('Save')}
            </Button>
            <Button
              variant="link"
              onClick={onClose}
              isDisabled={isSubmitting || updateSecurityGroup.isPending}
            >
              {t('Cancel')}
            </Button>
          </ModalFooter>
        </Modal>
      )}
    </Formik>
  );
};

export default SecurityGroupEditRulesModal;
