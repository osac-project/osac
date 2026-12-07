import { Link } from 'react-router-dom';
import { Content, Stack, StackItem } from '@patternfly/react-core';

import { useTranslation } from '../../hooks/useTranslation';

const ProviderRatesHelp = () => {
  const { t } = useTranslation();

  return (
    <Stack hasGutter>
      <StackItem>
        <Content component="p">{t('Rates are read as per second.')}</Content>
        <Content component="p">
          {t('Hourly rates are derived by OSAC using × 3,600; monthly rates use × 730 hours.')}
        </Content>
        <Content component="p">
          {t(
            'Dimension names and values must match OSAC exactly in Catalog pricing inputs, or a rate has no matching row.',
          )}
        </Content>
        <Content component="p">
          {t(
            'Some provider rate shapes are not shown when they cannot be represented by OSAC dimensions.',
          )}
        </Content>
        <Content component="p">
          {t('Rates are read-only and managed in the billing provider.')}
        </Content>
      </StackItem>
      <StackItem>
        <Link to="/admin/catalog-inventory">{t('Catalog inventory')}</Link>
      </StackItem>
    </Stack>
  );
};

export default ProviderRatesHelp;
