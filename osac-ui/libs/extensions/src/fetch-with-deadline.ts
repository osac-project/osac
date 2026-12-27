export const fetchWithDeadline = <Value>(
  fetcher: () => Promise<Value>,
  deadlineMs: number,
  timeoutMessage: string,
): Promise<Value> => {
  let timeoutId: ReturnType<typeof setTimeout> | undefined;
  const deadline = new Promise<never>((_resolve, reject) => {
    timeoutId = setTimeout(() => reject(new Error(timeoutMessage)), deadlineMs);
  });
  const fetchResult = new Promise<Value>((resolve) => resolve(fetcher()));

  return Promise.race([fetchResult, deadline]).finally(() => {
    if (timeoutId !== undefined) {
      clearTimeout(timeoutId);
    }
  });
};
