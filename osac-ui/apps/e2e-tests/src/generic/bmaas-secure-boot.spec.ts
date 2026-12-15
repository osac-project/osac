import { test } from '@playwright/test';

test.describe('BMaaS UEFI Secure Boot', () => {
  test.skip('creates declared resources and verifies Required instance behavior', () => {
    // Create uniquely named BareMetalInstanceType and DiskImage resources with
    // explicit Secure Boot declarations, recording their returned identities.
    // Enter BMI creation as the owning tenant, verify Preferred is selected by
    // default, choose Required, and confirm Required appears on Review.
    // Submit and verify either every synchronous declaration blocker or the
    // resulting BMI detail intention/provider-request state without claiming
    // firmware attestation.
    // Clean up only the recorded BMI, image, and type identities in reverse
    // dependency order, including when an assertion or create operation fails.
  });
});
