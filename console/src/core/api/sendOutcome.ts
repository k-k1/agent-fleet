/** An error from which the caller cannot tell whether the session received the prompt.
 *  prompt_left_in_box is one: the Agent typed the text and did not press Enter, so it may still
 *  sit in the terminal's input box, and a send from here would add a second copy to it. The
 *  Control Plane's memoSendUnknown counts the same code. */
export function deliveryUnconfirmed(code: string | undefined): boolean {
  return code === "delivery_unconfirmed" || code === "flush_failed" || code === "tmux_failed" || code === "prompt_left_in_box" ||
    /^http_5\d\d$/.test(code ?? "");
}
