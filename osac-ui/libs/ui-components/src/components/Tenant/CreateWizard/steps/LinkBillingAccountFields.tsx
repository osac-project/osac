import { useState } from 'react';
import {
  Alert,
  Button,
  Card,
  CardBody,
  EmptyState,
  EmptyStateBody,
  Flex,
  FlexItem,
  Stack,
  StackItem,
} from '@patternfly/react-core';
import InfoCircleIcon from '@patternfly/react-icons/dist/esm/icons/info-circle-icon';
import SyncAltIcon from '@patternfly/react-icons/dist/esm/icons/sync-alt-icon';

import { useTranslation } from '../../../../hooks/useTranslation';
import { SelectField, type SelectFieldOption } from '../../../Form/SelectField';

import './LinkBillingAccountFields.css';

interface LinkBillingAccountFieldsProps {
  providerOptions: SelectFieldOption[];
  options: SelectFieldOption[];
  providerName: string;
  isLoading: boolean;
  hasLoadError: boolean;
  isEmpty: boolean;
  allowBillingLater?: boolean;
  onSelect: (accountId: string | number) => void;
  onRefresh: () => Promise<boolean>;
}

const LinkBillingAccountFields = ({
  providerOptions,
  options,
  providerName,
  isLoading,
  hasLoadError,
  isEmpty,
  allowBillingLater = true,
  onSelect,
  onRefresh,
}: LinkBillingAccountFieldsProps) => {
  const { t } = useTranslation();
  const [isRefreshing, setIsRefreshing] = useState(false);
  const [announcement, setAnnouncement] = useState('');

  const refresh = async () => {
    setIsRefreshing(true);
    setAnnouncement('');
    const refreshed = await onRefresh();
    setIsRefreshing(false);
    if (refreshed) {
      setAnnouncement(t('Billing accounts refreshed'));
    }
  };

  return (
    <Stack hasGutter>
      <StackItem>
        <SelectField
          name="billingProvider"
          label={t('Billing provider')}
          fieldId="tenant-billing-provider"
          options={providerOptions}
          isRequired
          autoSelectSingleOption
          helperText={t('Link an existing {{provider}} billing account to this tenant.', {
            provider: providerName,
          })}
        />
      </StackItem>
      <StackItem>
        <SelectField
          name="billingAccountId"
          label={t('Billing account')}
          fieldId="tenant-billing-account"
          options={options}
          popperProps={{ maxWidth: 'trigger', preventOverflow: true }}
          isScrollable
          maxMenuHeight="min(320px, 50vh)"
          isRequired
          isDisabled={hasLoadError}
          isLoading={isLoading}
          placeholder={t('Select a billing account')}
          loadingPlaceholder={t('Retrieving {{provider}} billing accounts…', {
            provider: providerName,
          })}
          helperText={t(
            'Create the External ID on the billing account in your billing provider first, then link the tenant.',
          )}
          onSelect={onSelect}
        />
      </StackItem>
      <StackItem>
        <Card isCompact className="tenant-billing-refresh-hint">
          <CardBody>
            <Stack hasGutter>
              <StackItem>
                <Flex
                  alignItems={{ default: 'alignItemsCenter' }}
                  spaceItems={{ default: 'spaceItemsSm' }}
                  flexWrap={{ default: 'nowrap' }}
                >
                  <FlexItem>
                    <InfoCircleIcon className="tenant-billing-refresh-hint__icon" />
                  </FlexItem>
                  <FlexItem>{t("Don't see the right account?")}</FlexItem>
                </Flex>
              </StackItem>
              <StackItem>
                <Button
                  variant="link"
                  isInline
                  icon={<SyncAltIcon />}
                  iconPosition="end"
                  isDisabled={isLoading || isRefreshing}
                  aria-busy={isRefreshing || undefined}
                  onClick={() => void refresh()}
                >
                  {t('Refresh list')}
                </Button>
                <span role="status" className="pf-v6-screen-reader">
                  {announcement}
                </span>
              </StackItem>
            </Stack>
          </CardBody>
        </Card>
      </StackItem>
      {hasLoadError && (
        <StackItem>
          <Alert
            variant="danger"
            isInline
            title={
              allowBillingLater
                ? t('Could not load billing accounts. Try again, or choose Set up billing later.')
                : t('Could not load billing accounts. Try again.')
            }
            actionLinks={
              <Button variant="link" isDisabled={isRefreshing} onClick={() => void refresh()}>
                {t('Retry')}
              </Button>
            }
          />
        </StackItem>
      )}
      {isEmpty && (
        <StackItem>
          <EmptyState titleText={t('No billing accounts are available')} headingLevel="h3">
            <EmptyStateBody>
              {t(
                'No billing accounts are available. Create an account in the billing provider or choose Set up billing later.',
              )}
            </EmptyStateBody>
          </EmptyState>
        </StackItem>
      )}
    </Stack>
  );
};

export default LinkBillingAccountFields;
