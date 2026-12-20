import { createJsonRunStateStore } from '../shared/json_run_state';

/**
 * Non-sensitive run state, so cleanup only deletes the groups this instance
 * created. Deleting by name alone can remove a pre-existing group that happens
 * to use the configured name.
 */
interface SecurityGroupRunState {
  groups: { name: string; id: string }[];
}

const store = createJsonRunStateStore<SecurityGroupRunState>('osac-security-group-state');

const readRunState = (): SecurityGroupRunState => store.read({ groups: [] });

/** Record (or replace) a group this run created. */
export const recordCreatedSecurityGroup = (name: string, id: string): void => {
  const groups = readRunState().groups.filter((group) => group.name !== name);
  store.write({ groups: [...groups, { name, id }] });
};

/** Forget a recorded group before attempting to create it again. */
export const forgetCreatedSecurityGroup = (name: string): void => {
  store.write({ groups: readRunState().groups.filter((group) => group.name !== name) });
};

/** The groups this run recorded, with their ids. */
export const createdSecurityGroups = (): { name: string; id: string }[] => readRunState().groups;

/** Drop every recorded group, e.g. after the teardown processed them. */
export const forgetCreatedSecurityGroups = (): void => {
  store.write({ groups: [] });
};
