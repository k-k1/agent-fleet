/** An error from which the caller cannot tell whether the session received the prompt. */
export function deliveryUnconfirmed(code: string | undefined): boolean {
  return code === "delivery_unconfirmed" || code === "flush_failed" || code === "tmux_failed" || /^http_5\d\d$/.test(code ?? "");
}
