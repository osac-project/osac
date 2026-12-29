import { type CSSProperties } from 'react';
import { Truncate } from '@patternfly/react-core';

import './TruncatedText.css';

/**
 * The multi-line clamp class. PatternFly 6 has no multi-line clamp utility
 * (its truncate helpers are single-line only), so the `-webkit-line-clamp`
 * longhand pattern lives in the component's own CSS; the line budget arrives
 * per instance through the `--truncated-text-max-lines` custom property.
 */
export const truncatedTextWrappedClass = 'truncated-text__wrapped';

export interface TruncatedTextProps {
  content?: string | null;
  /**
   * Single-line mode: clips the normalized text at this many characters with
   * an omission marker. Mutually exclusive with {@link maxLines}.
   */
  maxCharsDisplayed?: number;
  /**
   * Multi-line mode: wraps the normalized text and caps it at this many
   * lines with an ellipsis. Mutually exclusive with {@link maxCharsDisplayed}.
   */
  maxLines?: number;
  fallback?: string;
  omissionContent?: string;
}

const TruncatedText = ({
  content,
  maxCharsDisplayed,
  maxLines,
  fallback = '—',
  omissionContent = '...',
}: TruncatedTextProps) => {
  if (maxLines !== undefined) {
    if (maxCharsDisplayed !== undefined) {
      throw new Error('TruncatedText: maxLines and maxCharsDisplayed are mutually exclusive');
    }

    const normalized = (content || '').replace(/\s+/g, ' ').trim();
    if (!normalized) {
      return <>{fallback}</>;
    }

    return (
      <span
        className={truncatedTextWrappedClass}
        style={{ '--truncated-text-max-lines': maxLines } as CSSProperties}
      >
        {normalized}
      </span>
    );
  }

  if (maxCharsDisplayed === undefined) {
    throw new Error('TruncatedText: set either maxLines or maxCharsDisplayed');
  }

  const normalized = (content || '').replace(/\s+/g, ' ').trim();
  if (!normalized) {
    return <>{fallback}</>;
  }

  return (
    <Truncate
      content={normalized}
      maxCharsDisplayed={maxCharsDisplayed}
      omissionContent={omissionContent}
    />
  );
};

export default TruncatedText;
