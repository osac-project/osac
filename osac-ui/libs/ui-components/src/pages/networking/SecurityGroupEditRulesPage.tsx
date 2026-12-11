import { useMemo } from 'react';
import { useNavigate, useParams } from 'react-router-dom';
import {
  ActionList,
  ActionListGroup,
  ActionListItem,
  Alert,
  Breadcrumb,
  BreadcrumbItem,
  Button,
  Stack,
  StackItem,
} from '@patternfly/react-core';
import { Formik } from 'formik';

import { SecurityGroups } from '@osac/types';

import { useGetResource, useUpdateResource } from '../../api/use-resource';
import OsacForm from '../../components/Form/OsacForm';
import {
  SECURITY_GROUPS_LIST_PATH,
  securityGroupDetailsPath,
} from '../../components/networking/security-group-list-utils';
import { SecurityGroupRuleSections } from '../../components/networking/SecurityGroupRuleSections';
import {
  type SecurityGroupRulesFormValues,
  buildRulesValidationSchema,
  formValuesToRules,
  isIcmpRejectionMessage,
  rulesToFormValues,
  securityGroupRulesEditingDisabledReason,
} from '../../components/networking/securityGroupRuleUtils';
import ListPage from '../../components/Page/ListPage';
import ListPageBody from '../../components/Page/ListPageBody';
import { useTranslation } from '../../hooks/useTranslation';
import { getErrorMessage } from '../../utils/error';

export const SecurityGroupEditRulesPage = () => {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const { id = '' } = useParams<{ id: string }>();

  // The form holds the rules it mounted with; a background refetch would give
  // the page newer data that Formik ignores. Load once, fresh, and then stop.
  const {
    data: securityGroupResponse,
    isLoading,
    isFetching,
    error,
  } = useGetResource(
    SecurityGroups,
    { id },
    {
      refetchInterval: false,
      refetchOnWindowFocus: false,
      refetchOnReconnect: false,
      refetchOnMount: 'always',
      staleTime: 0,
    },
  );
  const securityGroup = securityGroupResponse?.object;
  const updateSecurityGroup = useUpdateResource(SecurityGroups);

  const validationSchema = useMemo(() => buildRulesValidationSchema(t), [t]);
  const detailsPath = securityGroupDetailsPath(id);
  const securityGroupName = securityGroup?.metadata?.name ?? id;
  const editingDisabledReason = securityGroupRulesEditingDisabledReason(securityGroup, t);

  const updateErrorMessage = updateSecurityGroup.error
    ? getErrorMessage(updateSecurityGroup.error)
    : undefined;
  const icmpRejected = isIcmpRejectionMessage(updateErrorMessage);

  const initialValues: SecurityGroupRulesFormValues = {
    ingress: rulesToFormValues(securityGroup?.spec?.ingress),
    egress: rulesToFormValues(securityGroup?.spec?.egress),
  };

  return (
    <ListPage
      title={t('Edit rules')}
      description={t('Saving replaces every rule of the group on each workload that uses it.')}
      breadcrumb={
        <Breadcrumb>
          <BreadcrumbItem>
            <Button variant="link" isInline onClick={() => navigate(SECURITY_GROUPS_LIST_PATH)}>
              {t('Security groups')}
            </Button>
          </BreadcrumbItem>
          <BreadcrumbItem>
            <Button variant="link" isInline onClick={() => navigate(detailsPath)}>
              {securityGroupName}
            </Button>
          </BreadcrumbItem>
          <BreadcrumbItem isActive>{t('Edit rules')}</BreadcrumbItem>
        </Breadcrumb>
      }
    >
      <ListPageBody isLoading={isLoading || isFetching} error={error}>
        {editingDisabledReason ? (
          <Stack hasGutter>
            <StackItem>
              <Alert variant="warning" isInline title={editingDisabledReason} />
            </StackItem>
            <StackItem>
              <Button variant="link" onClick={() => navigate(detailsPath)}>
                {t('Back to security group')}
              </Button>
            </StackItem>
          </Stack>
        ) : (
          <Formik<SecurityGroupRulesFormValues>
            initialValues={initialValues}
            validationSchema={validationSchema}
            onSubmit={async (values) => {
              if (!securityGroup) {
                return;
              }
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
                navigate(detailsPath);
              } catch {
                // The mutation error is rendered above the form; keep the rows.
              }
            }}
          >
            {({ submitForm, isSubmitting, isValid }) => (
              <Stack hasGutter>
                {!!updateErrorMessage && (
                  <StackItem>
                    <Alert variant="danger" isInline title={t('Failed to save rules')}>
                      {updateErrorMessage}
                    </Alert>
                  </StackItem>
                )}

                <StackItem>
                  <OsacForm>
                    <SecurityGroupRuleSections icmpRejected={icmpRejected} />
                  </OsacForm>
                </StackItem>

                <StackItem>
                  <ActionList>
                    <ActionListGroup>
                      <ActionListItem>
                        <Button
                          variant="primary"
                          onClick={() => void submitForm()}
                          isDisabled={isSubmitting || updateSecurityGroup.isPending || !isValid}
                          isLoading={isSubmitting || updateSecurityGroup.isPending}
                        >
                          {t('Save')}
                        </Button>
                      </ActionListItem>
                      <ActionListItem>
                        <Button
                          variant="link"
                          onClick={() => navigate(detailsPath)}
                          isDisabled={isSubmitting || updateSecurityGroup.isPending}
                        >
                          {t('Cancel')}
                        </Button>
                      </ActionListItem>
                    </ActionListGroup>
                  </ActionList>
                </StackItem>
              </Stack>
            )}
          </Formik>
        )}
      </ListPageBody>
    </ListPage>
  );
};

export default SecurityGroupEditRulesPage;
