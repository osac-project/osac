import { Gallery, GalleryItem } from '@patternfly/react-core';

import type { AddOnOperator } from '@osac/types';

import AddOnOperatorOption from './AddOnOperatorOption';

interface AddOnOperatorPickerProps {
  operators: AddOnOperator[];
  selectedIds: string[];
  requiredDependencyIds: Set<string>;
  disabledReasons: Record<string, string | undefined>;
  version?: string;
  readOnly?: boolean;
  onToggle: (id: string) => void;
}

const AddOnOperatorPicker = ({
  operators,
  selectedIds,
  requiredDependencyIds,
  disabledReasons,
  version,
  readOnly = false,
  onToggle,
}: AddOnOperatorPickerProps) => (
  <Gallery hasGutter minWidths={{ default: '280px' }}>
    {operators.map((operator) => (
      <GalleryItem key={operator.id}>
        <AddOnOperatorOption
          operator={operator}
          selected={selectedIds.includes(operator.id)}
          required={requiredDependencyIds.has(operator.id)}
          disabledReason={disabledReasons[operator.id]}
          version={version}
          readOnly={readOnly}
          onToggle={onToggle}
        />
      </GalleryItem>
    ))}
  </Gallery>
);

export default AddOnOperatorPicker;
