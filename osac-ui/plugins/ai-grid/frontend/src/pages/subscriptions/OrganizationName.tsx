// A subscription's organization in a table cell or a details list: its name, or a warning when the
// organization no longer exists (subscriptionText.ts, organizationRefOf).
import { Link } from 'react-router-dom';
import { useVerifiedTenant } from '../organizations/tenantDirectory';
import { EMPTY_VALUE } from '../../utilities/format';
import { MissingLabel } from '../../components/MissingLabel';
import { MISSING_ORGANIZATION, missingOrganizationReason, type OrganizationRef } from './subscriptionText';

export const OrganizationName: React.FC<{ organization: OrganizationRef }> = ({ organization }) => {
  const { tenantId, name } = organization;
  const verified = useVerifiedTenant(tenantId);
  return organization.missing ? (
    <MissingLabel testId="subscription-organization-missing" reason={missingOrganizationReason(organization.id)}>
      {MISSING_ORGANIZATION}
    </MissingLabel>
  ) : verified && tenantId ? (
    <Link to={`/admin/tenants/${encodeURIComponent(tenantId)}`}>{name}</Link>
  ) : (
    <>{name || EMPTY_VALUE}</>
  );
};
