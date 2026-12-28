// The Agent's terminalState values that mean a screen of the CLI's own stands where its composer
// was. Keys typed into the pane then go to that screen (on agy's terms screen an Enter toggles the
// data-collection box), so nothing in the chat may send any. "compacting" leaves the composer up.
const SCREENS = new Set(["resume", "update", "connector_sign_in", "agy_setup"]);

export const terminalScreenUp = (termState: string): boolean => SCREENS.has(termState);
