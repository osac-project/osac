import { Tooltip } from '@patternfly/react-core';

export interface TruncatedTextProps {
  content?: string | null;
  maxCharsDisplayed: number;
  fallback?: string;
  omissionContent?: string;
}

/**
 * Single-line ellipsis for strings too long for their surface. Self-contained:
 * slices the string and renders a plain ellipsis with a tooltip for the full
 * value. The accessible name carries the full text (the visible remainder is
 * aria-hidden), so AT hears everything and nothing overflows its cell.
 */
const TruncatedText = ({
  content,
  maxCharsDisplayed,
  fallback = '—',
  omissionContent = '...',
}: TruncatedTextProps) => {
  const normalized = (content || '').replace(/\s+/g, ' ').trim();

  if (!normalized) {
    return <>{fallback}</>;
  }

  if (normalized.length <= maxCharsDisplayed) {
    return <>{normalized}</>;
  }

  return (
    <Tooltip content={normalized} position="top">
      <span tabIndex={0} aria-label={normalized}>
        <span aria-hidden="true">{`${normalized.slice(0, maxCharsDisplayed)}${omissionContent}`}</span>
      </span>
    </Tooltip>
  );
};

export default TruncatedText;
