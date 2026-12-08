// A subscription's organization in a table cell or a details list: its name, or a warning when the
// organization no longer exists (subscriptionText.ts, organizationRefOf).
import {
  MISSING_ORGANIZATION,
  type OrganizationRef,
  missingOrganizationReason,
} from './subscriptionText';
import { MissingLabel } from '../../components/MissingLabel';
import { EMPTY_VALUE } from '../../utilities/format';

export const OrganizationName: React.FC<{ organization: OrganizationRef }> = ({ organization }) =>
  organization.missing ? (
    <MissingLabel
      testId="subscription-organization-missing"
      reason={missingOrganizationReason(organization.id)}
    >
      {MISSING_ORGANIZATION}
    </MissingLabel>
  ) : (
    <>{organization.name || EMPTY_VALUE}</>
  );
