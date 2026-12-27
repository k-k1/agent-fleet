// Package consolepage is what the pages the Control Plane draws itself on the Console's origin share
// (the consent pages of the development IdP, /mcp and Workspace SSH): the shell they are drawn in,
// their response headers and the guard of their form POSTs.
package consolepage

import (
	"html/template"
	"net/http"
	"net/url"
)

// DefaultAccent is the accent colour of a deployment that set none.
const DefaultAccent = "#149ba7"

// SetHeaders is the header set of every such page.
func SetHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	// Never no-referrer: it makes the browser send "Origin: null" on this page's own form POST, which
	// SameOrigin refuses (observed: every submit got 403). same-origin still sends no Referer to the app.
	w.Header().Set("Referrer-Policy", "same-origin")
	// The page is a click target: refuse framing so it cannot be clicked through. No form-action:
	// Chromium applies it to the 302 that follows the POST too, so 'self' would block the return
	// to the app on its preview host (measured in headless Chromium). The page has no script and
	// the form's own action is fixed in the template.
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src 'self'; frame-ancestors 'none'; base-uri 'none'")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
}

// Shell returns a copy of the parts the pages are made of, for the caller to add its own page to.
func Shell() *template.Template { return template.Must(shell.Clone()) }

// shell is never executed: a template that has been can no longer be cloned. The page is inline CSS only (the CSP
// allows no script, font or remote style). Dark is the Console's default; the light tokens apply
// under prefers-color-scheme. --accent is the deployment's brand colour.
var shell = template.Must(template.New("shell").Parse(`{{define "devidp-shell-css"}}:root{--bg:#1e1e1e;--panel:#181818;--panel2:#141414;--border:#333;--fg:#ddd;--muted:#888;--accent-fg:#fff;--warn:#e0a23a;--sel:#ffffff12}
@media (prefers-color-scheme: light){:root{--bg:#f4f5f7;--panel:#fff;--panel2:#eaecef;--border:#d2d6dc;--fg:#1c2024;--muted:#4b5563;--sel:#00000009;--warn:#a15c00}}
*{box-sizing:border-box}
body{margin:0;min-height:100vh;display:grid;place-items:center;background:var(--bg);color:var(--fg);font:15px/1.5 system-ui,-apple-system,"Segoe UI","Hiragino Sans","Noto Sans JP",sans-serif;padding:24px}
.card{width:100%;max-width:440px;background:var(--panel);border:1px solid var(--border);border-radius:14px;overflow:hidden;box-shadow:0 10px 40px #0006}
.top{display:flex;flex-wrap:wrap;align-items:center;gap:6px 10px;padding:14px 20px;border-bottom:1px solid var(--border);background:var(--panel2)}
.top img{flex:none;width:28px;height:28px;border-radius:7px}
.top .brand{font-weight:600;letter-spacing:.01em}
.top .dep{color:var(--muted);font-size:13px;min-width:0;max-width:100%;overflow-wrap:anywhere}
.badge{margin-left:auto;flex:none;font-size:11px;font-weight:700;letter-spacing:.08em;color:var(--warn);border:1px solid currentColor;border-radius:999px;padding:2px 8px}
.body{padding:22px 20px 18px}
h1{font-size:20px;margin:0 0 6px}
.lead{color:var(--muted);margin:0 0 16px;font-size:14px}
{{end}}
{{define "devidp-top"}}<div class="top"><img src="{{.Icon}}" alt=""><span class="brand">Agent Fleet</span>{{if .BrandLabel}}<span class="dep">· {{.BrandLabel}}</span>{{end}}<span class="badge">DEV IdP</span></div>{{end}}`))

// SameOrigin is the cross-site guard for a form POST of such a page: a browser that sends Origin or
// Sec-Fetch-Site must say it came from the Console origin itself.
func SameOrigin(publicBaseURL string, r *http.Request) bool {
	base, err := url.Parse(publicBaseURL)
	if err != nil || base.Host == "" {
		return false
	}
	want := base.Scheme + "://" + base.Host
	if o := r.Header.Get("Origin"); o != "" && o != want {
		return false
	}
	if sf := r.Header.Get("Sec-Fetch-Site"); sf != "" && sf != "same-origin" {
		return false
	}
	return true
}
