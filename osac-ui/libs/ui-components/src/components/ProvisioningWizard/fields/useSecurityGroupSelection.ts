import { useEffect, useRef } from 'react';

import type { SecurityGroup } from '@osac/types';

import { type ResourceSelectValue } from '../../Form/resourceSelectValue';

interface UseSecurityGroupSelectionOptions {
  scope: string;
  securityGroups: SecurityGroup[];
  selectedSecurityGroups: ResourceSelectValue[];
  isDisabled: boolean;
  isLoading: boolean;
  hasError: boolean;
  hasData: boolean;
  setValue: (value: ResourceSelectValue[], shouldValidate?: boolean) => void | Promise<unknown>;
}

const toResourceSelectValue = (group: SecurityGroup): ResourceSelectValue => ({
  id: group.id,
  name: group.metadata?.name ?? group.id,
});

/**
 * Keeps the security-group selection in step with the virtual-network
 * scope, as the single writer of the field's automatic changes. Each
 * scope is decided once, when its eligible list has loaded: a selection
 * that is still valid for the scope is kept (a catalog-governed form
 * prefills the whole attachment together), an invalid one is dropped,
 * and a sole eligible group is selected automatically. An empty scope
 * clears the selection once a network was selected before. While the
 * scope stays unchanged the selection is never touched: picks, clears
 * and list refetches all belong to the user.
 */
export const useSecurityGroupSelection = ({
  scope,
  securityGroups,
  selectedSecurityGroups,
  isDisabled,
  isLoading,
  hasError,
  hasData,
  setValue,
}: UseSecurityGroupSelectionOptions) => {
  const previousScopeRef = useRef<string | null>(null);

  useEffect(() => {
    const previousScope = previousScopeRef.current;
    if (previousScope === scope) {
      return;
    }
    if (!scope) {
      // No selected network leaves no valid choice. Clear only after a
      // real scope drop: on the initial mount a catalog-governed form
      // may already carry a prefilled attachment.
      previousScopeRef.current = scope;
      if (previousScope !== null && selectedSecurityGroups.length > 0) {
        void setValue([], false);
      }
      return;
    }
    if (isDisabled || isLoading || hasError || !hasData) {
      // Wait for the scope's eligible list before deciding anything.
      return;
    }
    previousScopeRef.current = scope;
    const keptSelections = selectedSecurityGroups.filter((selected) =>
      securityGroups.some((group) => group.id === selected.id),
    );
    if (keptSelections.length > 0) {
      // The selection is valid for this scope; drop only entries the
      // scope's list does not offer.
      if (keptSelections.length !== selectedSecurityGroups.length) {
        void setValue(keptSelections, true);
      }
      return;
    }
    if (securityGroups.length === 1) {
      void setValue([toResourceSelectValue(securityGroups[0])], true);
      return;
    }
    if (selectedSecurityGroups.length > 0) {
      // The selection belongs to the previous scope.
      void setValue([], false);
    }
  }, [
    hasData,
    hasError,
    isDisabled,
    isLoading,
    scope,
    securityGroups,
    selectedSecurityGroups,
    setValue,
  ]);
};
