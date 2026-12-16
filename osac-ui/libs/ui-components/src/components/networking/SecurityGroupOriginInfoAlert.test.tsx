import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import SecurityGroupOriginInfoAlert from './SecurityGroupOriginInfoAlert';

describe('SecurityGroupOriginInfoAlert', () => {
  it('explains a system-managed group', () => {
    render(<SecurityGroupOriginInfoAlert origin="default" />);

    expect(
      screen.getByText(
        'This security group is managed by the system as a tenant default. You can edit its rules, but it cannot be deleted.',
      ),
    ).toBeInTheDocument();
  });

  it('explains an auto-created group', () => {
    render(<SecurityGroupOriginInfoAlert origin="auto" />);

    expect(
      screen.getByText(
        'This security group was created automatically for the workload that uses it. Its rules cannot be edited, and it is deleted together with that workload.',
      ),
    ).toBeInTheDocument();
  });

  it('renders nothing for an ordinary group', () => {
    const { container } = render(<SecurityGroupOriginInfoAlert origin={undefined} />);

    expect(container).toBeEmptyDOMElement();
  });
});
