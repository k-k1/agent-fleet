// The Assistant's messages whose end was on screen in this tab. Without imports, for the notification rules.
const shown = new Set<string>();

export const messageShown = (id: string): void => void shown.add(id);
export const wasMessageShown = (id: string): boolean => shown.has(id);
