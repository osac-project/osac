/**
 * Seed values for the Security group UI tests.
 *
 * Names are instance-suffixed, and the virtual network is resolved from the
 * deployment unless the operator pins one. The suite never provisions a virtual
 * network: a user-created network only reaches READY through operator feedback.
 */
import { withInstance } from './test_data';

/** Group created by the create flow and asserted in the list. */
export const securityGroupCreateName = withInstance('security-group-e2e');

/** Group the edit flow creates and then changes. */
export const securityGroupEditName = withInstance('security-group-edit-e2e');

/** Group the edit flow uses to verify that Cancel discards changes. */
export const securityGroupCancelName = withInstance('security-group-cancel-e2e');

/** Inbound port the edit flow adds. */
export const securityGroupEditInboundPort = '80';
