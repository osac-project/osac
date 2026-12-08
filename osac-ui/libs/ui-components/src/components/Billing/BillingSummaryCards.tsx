import {
  Card,
  CardBody,
  CardTitle,
  Flex,
  FlexItem,
  Grid,
  GridItem,
  Title,
} from '@patternfly/react-core';
import CheckCircleIcon from '@patternfly/react-icons/dist/esm/icons/check-circle-icon';
import UsersIcon from '@patternfly/react-icons/dist/esm/icons/users-icon';

import { useTranslation } from '../../hooks/useTranslation';
import { SubtleContent } from '../SubtleContent/SubtleContent';

interface BillingSummaryCardsProps {
  providerName: string;
  activeAccountCount?: number;
  linkedTenantCount?: number;
}

const formatCount = (count?: number) => (count === undefined ? '—' : String(count));

const BillingSummaryCards = ({
  providerName,
  activeAccountCount,
  linkedTenantCount,
}: BillingSummaryCardsProps) => {
  const { t } = useTranslation();
  const cards = [
    {
      label: t('Active {{provider}} accounts', { provider: providerName }),
      value: formatCount(activeAccountCount),
      hint: t('Accounts with Active status in {{provider}}', { provider: providerName }),
      Icon: CheckCircleIcon,
    },
    {
      label: t('Linked OSAC tenants'),
      value: formatCount(linkedTenantCount),
      hint: t('OSAC tenants linked to {{provider}} accounts', { provider: providerName }),
      Icon: UsersIcon,
    },
  ];

  return (
    <Grid hasGutter>
      {cards.map((card) => (
        <GridItem key={card.label} md={6}>
          <Card component="article" aria-label={card.label} isFullHeight>
            <CardTitle>
              <Flex alignItems={{ default: 'alignItemsCenter' }}>
                <FlexItem>
                  <card.Icon aria-hidden />
                </FlexItem>
                <FlexItem>{card.label}</FlexItem>
              </Flex>
            </CardTitle>
            <CardBody>
              <Title headingLevel="h2" size="4xl" className="pf-v6-u-mb-0">
                {card.value}
              </Title>
              <SubtleContent component="p" className="pf-v6-u-font-size-sm pf-v6-u-mt-sm">
                {card.hint}
              </SubtleContent>
            </CardBody>
          </Card>
        </GridItem>
      ))}
    </Grid>
  );
};

export default BillingSummaryCards;
