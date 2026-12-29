// Whether the Assistant's conversation is on screen. Without imports, for the notification rules.
let talks = 0;
/** A conversation is on screen, not only "To do", until the returned function is called. */
export function talkMounted(): () => void {
  talks++;
  return () => {
    talks--;
  };
}
export const talkOnScreen = (): boolean => talks > 0 && !document.hidden;
