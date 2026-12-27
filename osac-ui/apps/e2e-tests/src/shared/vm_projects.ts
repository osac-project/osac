// Playwright accepts --project=name or --project name ... and treats only * as a wildcard.
export const requestsVmHappyFlow = (args: string[]): boolean => {
  let readingProjects = false;
  for (const arg of args) {
    if (arg.startsWith('-')) {
      readingProjects = arg === '--project';
    }
    if (!readingProjects && !arg.startsWith('--project=')) {
      continue;
    }
    const selector = arg.replace(/^--project=/, '');
    if (/^[a-z0-9_*-]+$/i.test(selector)) {
      const pattern = new RegExp(`^${selector.replace(/\*+/g, '.*')}$`, 'i');
      if (pattern.test('vmaas_full_happy_basic') || pattern.test('vmaas-all-full-flows')) {
        return true;
      }
    }
  }
  return false;
};
