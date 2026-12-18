import { Breadcrumb, BreadcrumbItem, Label } from '@patternfly/react-core';
import { Link, useParams } from 'react-router-dom';
import { DetailsList } from '../../components/DetailsList';
import { DetailsSection } from '../../components/DetailsSection';
import { RelativeTime } from '../../components/RelativeTime';
import { PageStateSection } from '../../components/states/PageStateSection';
import { useCatalogPages } from '../../pages/catalogPages';
import { modelNotFound } from '../../pages/models/modelUtils';
import { creationTime, phaseLabel, useFulfillmentModel } from './useFulfillmentModels';

export const FulfillmentModelDetailsPage = () => {
  const { id = '' } = useParams();
  const { modelsPath } = useCatalogPages();
  const { data: model, loaded, error, refresh } = useFulfillmentModel(id);
  const title = model?.id ?? id;
  const created = model && creationTime(model);
  const spec = model?.spec;

  return (
    <PageStateSection
      title={title}
      description="Read-only model from OSAC Fulfillment."
      status={model && <Label>{phaseLabel(model)}</Label>}
      breadcrumb={
        <Breadcrumb>
          <BreadcrumbItem>
            <Link to={modelsPath}>Models</Link>
          </BreadcrumbItem>
          <BreadcrumbItem isActive>{title}</BreadcrumbItem>
        </Breadcrumb>
      }
      loaded={loaded}
      error={error}
      onRetry={() => void refresh()}
      subject="Models"
      object="model"
      loadingLabel="Loading model"
      notFound={modelNotFound(id, modelsPath)}
    >
      {model && (
        <DetailsSection title="Deployment">
          <DetailsList
            items={[
              { term: 'Resource name', value: model.id },
              { term: 'Model URI', value: spec?.model?.uri },
              { term: 'Base configurations', value: spec?.baseRefs.join(', ') },
              { term: 'Runtime', value: spec?.runtime },
              { term: 'Replicas', value: spec?.scaling ? 'Autoscaled' : spec?.replicas },
              { term: 'Clusters', value: model.status?.placement?.selectedClusters.join(', ') },
              { term: 'Status details', value: model.status?.message || model.status?.reason },
              { term: 'Created', value: created && <RelativeTime time={created} /> },
            ]}
          />
        </DetailsSection>
      )}
    </PageStateSection>
  );
};
