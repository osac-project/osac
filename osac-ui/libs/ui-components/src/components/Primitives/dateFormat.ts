export type TimestampFormat = 'Full' | 'Date' | 'Time';

const DISPLAY_FORMAT = new Intl.DateTimeFormat('en-US', {
  month: 'numeric',
  day: 'numeric',
  year: 'numeric',
  hour: '2-digit',
  minute: '2-digit',
  hour12: false,
});

const DATE_FORMAT = new Intl.DateTimeFormat('en-US', {
  month: 'short',
  day: 'numeric',
  year: 'numeric',
});

const TIME_FORMAT = new Intl.DateTimeFormat('en-US', {
  hour: 'numeric',
  minute: '2-digit',
  second: '2-digit',
  hour12: true,
});

/** Formats a date with the same formats used by the Timestamp component. */
export const formatTimestamp = (date: Date, format: TimestampFormat = 'Full'): string => {
  switch (format) {
    case 'Date':
      return DATE_FORMAT.format(date);
    case 'Time':
      return TIME_FORMAT.format(date);
    default:
      return DISPLAY_FORMAT.format(date);
  }
};
