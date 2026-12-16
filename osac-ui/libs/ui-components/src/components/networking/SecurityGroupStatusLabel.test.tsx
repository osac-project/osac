import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import type { SecurityGroup } from '@osac/types';
import { ConditionStatus, SecurityGroupConditionType, SecurityGroupState } from '@osac/types';

import { SecurityGroupStatusLabel } from './SecurityGroupStatusLabel';

const securityGroup = (status: Record<string, unknown>): SecurityGroup =>
  ({
    $typeName: 'osac.public.v1.SecurityGroup',
    id: 'sg-1',
    metadata: { name: 'sg-web' },
    status,
  }) as unknown as SecurityGroup;

const readyCondition = (reason?: string) => ({
  $typeName: 'osac.public.v1.SecurityGroupCondition',
  type: SecurityGroupConditionType.READY,
  status: ConditionStatus.TRUE,
  ...(reason ? { reason } : {}),
});

describe('SecurityGroupStatusLabel', () => {
  it('maps PENDING to progressing/Provisioning', () => {
    render(
      <SecurityGroupStatusLabel
        securityGroup={securityGroup({ state: SecurityGroupState.PENDING })}
      />,
    );
    expect(screen.getByText('Provisioning')).toBeInTheDocument();
  });

  it('maps READY to ready/Ready', () => {
    render(
      <SecurityGroupStatusLabel
        securityGroup={securityGroup({
          state: SecurityGroupState.READY,
          conditions: [readyCondition('Succeeded')],
        })}
      />,
    );
    expect(screen.getByText('Ready')).toBeInTheDocument();
  });

  it('shows Applying rules while the READY condition is absent', () => {
    render(
      <SecurityGroupStatusLabel
        securityGroup={securityGroup({ state: SecurityGroupState.READY, conditions: [] })}
      />,
    );
    expect(screen.getByText('Applying rules')).toBeInTheDocument();
  });

  it('shows Applying rules while the READY condition reason is Updating', () => {
    render(
      <SecurityGroupStatusLabel
        securityGroup={securityGroup({
          state: SecurityGroupState.READY,
          conditions: [readyCondition('Updating')],
        })}
      />,
    );
    expect(screen.getByText('Applying rules')).toBeInTheDocument();
  });

  it('maps FAILED to failed/Failed', () => {
    render(
      <SecurityGroupStatusLabel
        securityGroup={securityGroup({ state: SecurityGroupState.FAILED })}
      />,
    );
    expect(screen.getByText('Failed')).toBeInTheDocument();
  });

  it('maps DELETING to progressing/Deleting', () => {
    render(
      <SecurityGroupStatusLabel
        securityGroup={securityGroup({ state: SecurityGroupState.DELETING })}
      />,
    );
    expect(screen.getByText('Deleting')).toBeInTheDocument();
  });

  it('maps undefined to unspecified/Unknown', () => {
    render(<SecurityGroupStatusLabel />);
    expect(screen.getByText('Unknown')).toBeInTheDocument();
  });

  it('maps UNSPECIFIED to unspecified/Unknown', () => {
    render(
      <SecurityGroupStatusLabel
        securityGroup={securityGroup({ state: SecurityGroupState.UNSPECIFIED })}
      />,
    );
    expect(screen.getByText('Unknown')).toBeInTheDocument();
  });

  it('shows Updating for a ready group whose rules are updating', () => {
    render(
      <SecurityGroupStatusLabel
        state={SecurityGroupState.READY}
        message="SecurityGroup rules are updating."
      />,
    );
    expect(screen.getByText('Updating')).toBeInTheDocument();
    expect(screen.queryByText('Ready')).not.toBeInTheDocument();
  });

  it('keeps Ready for an unrelated message', () => {
    render(<SecurityGroupStatusLabel state={SecurityGroupState.READY} message="Rules synced" />);
    expect(screen.getByText('Ready')).toBeInTheDocument();
  });
});
