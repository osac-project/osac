import { NotificationSeverity, NotificationState } from '@osac/types';

export type SeverityFilterValue = 'info' | 'warning' | 'critical';
export const SEVERITY_PARAM = 'severity';
export const isSeverityFilterValue = (value: string): value is SeverityFilterValue =>
  value === 'info' || value === 'warning' || value === 'critical';
export const SEVERITY_FILTER_TO_ENUM: Record<SeverityFilterValue, NotificationSeverity> = {
  info: NotificationSeverity.INFO,
  warning: NotificationSeverity.WARNING,
  critical: NotificationSeverity.CRITICAL,
};

export type StateFilterValue = 'unread' | 'read';
export const STATE_PARAM = 'state';
export const isStateFilterValue = (value: string): value is StateFilterValue =>
  value === 'unread' || value === 'read';
export const STATE_FILTER_TO_ENUM: Record<StateFilterValue, NotificationState> = {
  unread: NotificationState.UNREAD,
  read: NotificationState.READ,
};

export const FILTER_PARAMS = [SEVERITY_PARAM, STATE_PARAM];
