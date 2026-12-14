/** Clean up independent resources even if another cleanup step fails. */
export const cleanupGpuResizeResources = async (options: {
  vmCreated: boolean;
  currentType: string;
  createdTypes: readonly string[];
  deleteVm: () => Promise<void>;
  deleteType: (name: string) => Promise<void>;
  deleteQuota: () => Promise<void>;
  close: () => Promise<void>;
  reportRetainedType: (name: string) => void;
}): Promise<unknown[]> => {
  const errors: unknown[] = [];
  let vmDeleted = !options.vmCreated;
  if (options.vmCreated) {
    try {
      await options.deleteVm();
      vmDeleted = true;
    } catch (error) {
      errors.push(error);
    }
  }
  for (const name of [...options.createdTypes].reverse()) {
    if (!vmDeleted && name === options.currentType) {
      options.reportRetainedType(name);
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
