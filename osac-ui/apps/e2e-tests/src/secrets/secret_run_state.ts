import { createJsonRunStateStore } from '../shared/json_run_state';

/**
 * Non-sensitive run state, so cleanup only deletes the Secrets this instance
 * created. Deleting by name alone can remove a pre-existing Secret that happens
 * to use the same name. Only names and ids are stored, never secret data.
 */
interface SecretRunState {
  secrets: { name: string; id: string }[];
}

const store = createJsonRunStateStore<SecretRunState>('osac-secret-state');

const readRunState = (): SecretRunState => store.read({ secrets: [] });

/** Record (or replace) a Secret this run created. */
export const recordCreatedSecret = (name: string, id: string): void => {
  const secrets = readRunState().secrets.filter((secret) => secret.name !== name);
  store.write({ secrets: [...secrets, { name, id }] });
};

/** Forget a recorded Secret before attempting to create it again. */
export const forgetCreatedSecret = (name: string): void => {
  store.write({ secrets: readRunState().secrets.filter((secret) => secret.name !== name) });
};

/** The Secrets this run recorded, with their ids. */
export const createdSecrets = (): { name: string; id: string }[] => readRunState().secrets;

/** Drop every recorded Secret, e.g. after the teardown processed them. */
export const forgetCreatedSecrets = (): void => {
  store.write({ secrets: [] });
};
