import { Link } from 'react-router-dom';
import { Alert, Content } from '@patternfly/react-core';

import { useTranslation } from '../../hooks/useTranslation';

const ProviderRatesHelp = () => {
  const { t } = useTranslation();

  return (
    <Alert
      variant="info"
      isInline
      title={t('Rates are read-only and managed in the billing provider')}
    >
      <Content component="p">{t('Rates are read as per second.')}</Content>
      <Content component="p">
        {t('Hourly rates are derived by OSAC using × 3,600; monthly rates use × 730 hours.')}
      </Content>
      <Content component="p">
        {t('Dimension names and values must match OSAC exactly in the')}{' '}
        <Link to="/admin/catalog-inventory">{t('Catalog inventory')}</Link>
        {t(', or a rate has no matching row.')}
      </Content>
      <Content component="p">
        {t(
          'Some provider rate shapes are not shown when they cannot be represented by OSAC dimensions.',
        )}
      </Content>
    </Alert>
  );
};

export default ProviderRatesHelp;
