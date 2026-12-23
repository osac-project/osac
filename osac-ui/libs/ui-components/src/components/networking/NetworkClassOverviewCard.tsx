import {
  Card,
  CardBody,
  CardTitle,
  Content,
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  Stack,
  StackItem,
} from '@patternfly/react-core';

import { type NetworkClass, type NetworkManager } from '@osac/types/private';

import NetworkClassStatusLabel from './NetworkClassStatusLabel';
import { useTranslation } from '../../hooks/useTranslation';
import { displayValue } from '../../utils/detailFormatters';

interface NetworkClassOverviewCardProps {
  networkClass: NetworkClass;
}

const ManagerDescription = ({
  configuredName,
  resolved,
}: {
  configuredName?: string;
  resolved?: NetworkManager;
}) => {
  const { t } = useTranslation();

  if (!configuredName) {
    return (
      <DescriptionListDescription>
        {t('None (virtual machines are disabled)')}
      </DescriptionListDescription>
    );
  }
  if (resolved) {
    return (
      <DescriptionListDescription>
        <Stack>
          <StackItem>{resolved.name}</StackItem>
          <StackItem>{resolved.ansibleRole}</StackItem>
        </Stack>
      </DescriptionListDescription>
    );
  }
  return (
    <DescriptionListDescription>
      <Stack>
        <StackItem>{configuredName}</StackItem>
        <StackItem>{t('(not resolved yet)')}</StackItem>
      </Stack>
    </DescriptionListDescription>
  );
};

const IcmpDescription = ({ securityGroupIcmp }: { securityGroupIcmp?: boolean }) => {
  const { t } = useTranslation();

  if (securityGroupIcmp === undefined) {
    return <DescriptionListDescription>{t('Unknown')}</DescriptionListDescription>;
  }
  if (securityGroupIcmp) {
    return <DescriptionListDescription>{t('Supported')}</DescriptionListDescription>;
  }
  return (
    <DescriptionListDescription>
      <Stack>
        <StackItem>{t('Not supported')}</StackItem>
        <StackItem>
          {t(
            'A network manager does not support ICMP rules, so security groups reject them. The All protocol still includes ICMP.',
          )}
        </StackItem>
      </Stack>
    </DescriptionListDescription>
  );
};

const NetworkClassOverviewCard = ({ networkClass }: NetworkClassOverviewCardProps) => {
  const { t } = useTranslation();

  const status = networkClass.status;
  const networkManagers = status?.networkManagers;
  const supportsEastWestEthernet =
    networkClass.spec?.eastWestCapabilities?.supportsEastWestEthernet === true;

  return (
    <Card>
      <CardTitle>{displayValue(networkClass.title)}</CardTitle>
      <CardBody>
        <Stack hasGutter>
          <StackItem>
            <Content component="p">{networkClass.description}</Content>
          </StackItem>
          <StackItem>
            <DescriptionList columnModifier={{ default: '1Col', lg: '3Col' }}>
              <DescriptionListGroup>
                <DescriptionListTerm>{t('Status')}</DescriptionListTerm>
                <DescriptionListDescription>
                  <NetworkClassStatusLabel state={status?.state} />
                </DescriptionListDescription>
              </DescriptionListGroup>
              <DescriptionListGroup>
                <DescriptionListTerm>{t('Fabric manager')}</DescriptionListTerm>
                <ManagerDescription
                  configuredName={networkClass.fabricManager}
                  resolved={networkManagers?.fabric}
                />
              </DescriptionListGroup>
              <DescriptionListGroup>
                <DescriptionListTerm>{t('East-west Ethernet')}</DescriptionListTerm>
                <DescriptionListDescription>
                  {supportsEastWestEthernet ? t('Supported') : t('Not supported')}
                </DescriptionListDescription>
              </DescriptionListGroup>
              {status?.message && (
                <DescriptionListGroup>
                  <DescriptionListTerm>{t('Message')}</DescriptionListTerm>
                  <DescriptionListDescription>{status.message}</DescriptionListDescription>
                </DescriptionListGroup>
              )}
              <DescriptionListGroup>
                <DescriptionListTerm>{t('Network type')}</DescriptionListTerm>
                <DescriptionListDescription>
                  {displayValue(status?.networkType)}
                </DescriptionListDescription>
              </DescriptionListGroup>
              <DescriptionListGroup>
                <DescriptionListTerm>{t('Kubernetes manager')}</DescriptionListTerm>
                <ManagerDescription
                  configuredName={networkClass.k8sManager}
                  resolved={networkManagers?.kubernetes}
                />
              </DescriptionListGroup>
              <DescriptionListGroup>
                <DescriptionListTerm>{t('ICMP in security groups')}</DescriptionListTerm>
                <IcmpDescription securityGroupIcmp={status?.securityGroupIcmp} />
              </DescriptionListGroup>
            </DescriptionList>
          </StackItem>
        </Stack>
      </CardBody>
    </Card>
  );
};

export default NetworkClassOverviewCard;
