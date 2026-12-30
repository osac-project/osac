import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import TruncatedText from './TruncatedText';

describe('TruncatedText', () => {
  it('renders the truncated text', () => {
    render(<TruncatedText content="hello world" maxCharsDisplayed={5} />);
    expect(screen.getByText(/hello/)).toBeInTheDocument();
  });

  it('renders the fallback for empty content', () => {
    render(<TruncatedText content="" maxCharsDisplayed={10} />);
    expect(screen.getByText('—')).toBeInTheDocument();
  });

  it('normalizes whitespace', () => {
    render(<TruncatedText content={'  extra   spaces \n here  '} maxCharsDisplayed={100} />);
    expect(screen.getByText(/extra spaces here/)).toBeInTheDocument();
  });
});
