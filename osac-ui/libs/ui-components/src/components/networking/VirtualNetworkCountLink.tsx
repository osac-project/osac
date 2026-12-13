import { Link } from 'react-router-dom';

import VirtualNetworkLoadedField from './VirtualNetworkLoadedField';

interface VirtualNetworkCountLinkProps {
  to: string;
  count: number;
  ariaLabel: string;
  unavailableAriaLabel: string;
  isLoading?: boolean;
  error?: unknown;
}

/** A virtual network inventory counter that links to the filtered child list. */
const VirtualNetworkCountLink = ({
  to,
  count,
  ariaLabel,
  unavailableAriaLabel,
  isLoading,
  error,
}: VirtualNetworkCountLinkProps) => (
  <VirtualNetworkLoadedField
    unavailableAriaLabel={unavailableAriaLabel}
    isLoading={isLoading}
    error={error}
  >
    <Link to={to} aria-label={ariaLabel}>
      {count}
    </Link>
  </VirtualNetworkLoadedField>
);

export default VirtualNetworkCountLink;
