/** A missing result after a failed create is inconclusive: the request may still complete. */
export const confirmPossiblyCreatedVm = (stdout: string, name: string): void => {
  const result: unknown = JSON.parse(stdout);
  const instances = Array.isArray(result) ? result : [result];
  if (
    instances.length !== 1 ||
    instances[0] === null ||
    typeof instances[0] !== 'object' ||
    (instances[0] as { metadata?: { name?: string } }).metadata?.name !== name
  ) {
    throw new Error(
      `Cannot confirm creation of VM '${name}'; retaining its resources for inspection.`,
    );
  }
};

/** Clean up independent resources even if another cleanup step fails. */
export const cleanupGpuResizeResources = async (options: {
  vmCreationAttempted: boolean;
  currentType: string;
  createdTypes: readonly string[];
  deleteVm: () => Promise<void>;
  deleteType: (name: string) => Promise<void>;
  deleteQuota: () => Promise<void>;
  close: () => Promise<void>;
  reportRetainedType: (name: string) => void;
}): Promise<unknown[]> => {
  const errors: unknown[] = [];
  let vmDeleted = !options.vmCreationAttempted;
  if (options.vmCreationAttempted) {
    try {
      await options.deleteVm();
      vmDeleted = true;
    } catch (error) {
      errors.push(error);
    }
  }
  for (const name of [...options.createdTypes].reverse()) {
    if (!vmDeleted && name === options.currentType) {
      try {
        options.reportRetainedType(name);
      } catch (error) {
        errors.push(error);
      }
      continue;
    }
    try {
      await options.deleteType(name);
    } catch (error) {
      errors.push(error);
    }
  }
  if (vmDeleted) {
    try {
      await options.deleteQuota();
    } catch (error) {
      errors.push(error);
    }
  }
  try {
    await options.close();
  } catch (error) {
    errors.push(error);
  }
  return errors;
};
