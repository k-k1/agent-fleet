/** An error from which the caller cannot tell whether the session received the prompt. */
export function deliveryUnconfirmed(code: string | undefined): boolean {
  return code === "delivery_unconfirmed" || code === "flush_failed" || code === "tmux_failed" || /^http_5\d\d$/.test(code ?? "");
}

/** The Agent typed the text and did not submit it (a dialog opened first, or the CLI did not take
 *  the submit): it may still sit in the terminal's input box, and a send from here adds a second
 *  copy to it. Not an unconfirmed delivery: nothing was submitted, so a transcript check settles
 *  nothing, and the way out is in the terminal (submit or clear the text there). The text may also
 *  be nowhere (a dialog can drop a paste), so a composer keeps its draft for it. */
export function promptLeftInBox(code: string | undefined): boolean {
  return code === "prompt_left_in_box";
}

/** An error after which the send may still be running, or may still be in the input box:
 *  deliveryUnconfirmed or promptLeftInBox. The Control Plane's memoSendUnknown counts the same codes. */
export function sendMayHaveLanded(code: string | undefined): boolean {
  return deliveryUnconfirmed(code) || promptLeftInBox(code);
}
