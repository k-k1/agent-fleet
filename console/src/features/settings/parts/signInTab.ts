// openSignInTab opens the tab a provider's sign-in page will be shown in. It has to run in the
// click's own task: the page's URL only exists after an async start call, and a window opened after
// that await is popup-blocked (Safari in particular). The tab starts blank and is pointed at the
// URL later; opener is cut by hand because noopener would make window.open return null, leaving
// nothing to navigate. Null means the browser blocked it.
export function openSignInTab(): Window | null {
  let w: Window | null = null;
  try {
    w = window.open("about:blank", "_blank");
  } catch {
    return null;
  }
  if (w) {
    try {
      w.opener = null;
    } catch {
      /* cross-origin opener is read-only in some engines; the tab still works */
    }
  }
  return w;
}
