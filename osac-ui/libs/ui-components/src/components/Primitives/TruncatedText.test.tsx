import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import TruncatedText, { truncatedTextWrappedClass } from './TruncatedText';

describe('TruncatedText', () => {
  it('renders short content unmodified', () => {
    render(<TruncatedText content="short text" maxCharsDisplayed={32} />);

    expect(screen.getByText('short text')).toBeInTheDocument();
  });

  it('collapses internal whitespace and trims the content', () => {
    render(<TruncatedText content={'  extra   spaces \n here  '} maxCharsDisplayed={32} />);

    expect(screen.getByText('extra spaces here')).toBeInTheDocument();
  });

  it('truncates content longer than maxCharsDisplayed with an omission marker', () => {
    render(<TruncatedText content="a very long piece of content" maxCharsDisplayed={10} />);

    const truncated = document.querySelector('.pf-v6-c-truncate__text');
    expect(truncated).not.toBeNull();
    expect(truncated?.textContent).toBe('a very lon');
    expect(document.querySelector('.pf-v6-c-truncate__omission')?.textContent).toBe('...');
  });

  it('renders an em dash fallback when content is missing', () => {
    render(<TruncatedText content={undefined} maxCharsDisplayed={32} />);

    expect(screen.getByText('—')).toBeInTheDocument();
  });

  it('renders a custom fallback when content is missing', () => {
    render(<TruncatedText content="" maxCharsDisplayed={32} fallback="No description" />);

    expect(screen.getByText('No description')).toBeInTheDocument();
  });

  describe('wrap mode', () => {
    it('renders the wrap clamp class carrying the line budget', () => {
      render(<TruncatedText content="a long announcement title that wraps" maxLines={2} />);

      const wrapped = document.querySelector<HTMLElement>(`.${truncatedTextWrappedClass}`);
      expect(wrapped).not.toBeNull();
      expect(wrapped?.textContent).toBe('a long announcement title that wraps');
      expect(wrapped?.style.getPropertyValue('--truncated-text-max-lines')).toBe('2');
    });

    it('collapses internal whitespace and trims the content', () => {
      render(<TruncatedText content={'  extra   spaces \n here  '} maxLines={2} />);

      const wrapped = document.querySelector<HTMLElement>(`.${truncatedTextWrappedClass}`);
      expect(wrapped?.textContent).toBe('extra spaces here');
    });

    it('does not render the wrap clamp class in single-line mode', () => {
      render(<TruncatedText content="a very long piece of content" maxCharsDisplayed={10} />);

      expect(document.querySelector(`.${truncatedTextWrappedClass}`)).toBeNull();
    });

    it('renders an em dash fallback when content is missing', () => {
      render(<TruncatedText content={undefined} maxLines={2} />);

      expect(screen.getByText('—')).toBeInTheDocument();
    });

    it('renders a custom fallback when content is missing', () => {
      render(<TruncatedText content="" maxLines={2} fallback="No title" />);

      expect(screen.getByText('No title')).toBeInTheDocument();
    });
  });

  describe('mode selection', () => {
    it('throws when maxLines and maxCharsDisplayed are set together', () => {
      expect(() =>
        render(<TruncatedText content="content" maxLines={2} maxCharsDisplayed={10} />),
      ).toThrow(/mutually exclusive/i);
    });

    it('throws when no truncation mode is set', () => {
      expect(() => render(<TruncatedText content="content" />)).toThrow(
        /set either maxLines or maxCharsDisplayed/,
      );
    });
  });
});
