/** @file Match VM project names in Playwright's command-line selectors. */

/** Check both --project forms, honoring Playwright's case-insensitive `*` wildcard. */
export const requestsVmProject = (args: string[], projectName: string): boolean => {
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
      if (pattern.test(projectName)) {
        return true;
      }
    }
  }
  return false;
};
