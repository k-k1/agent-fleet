package main

// Per-deployment branding: the favicon / PWA icon colour and a short label folded into
// the app name, so several deployments of the SAME image — production, a staging stack,
// a laptop — are told apart in a tab strip and on a phone's home screen instead of
// showing four identical teal cats.
//
// Everything here is decided when the asset is SERVED, never when the Console is built:
// one console bundle ships to every deployment, so a build-time colour would mean one
// image per environment. The Console is static files under consoleDir; the handlers
// below intercept exactly the branded ones and leave the rest to the FileServer.
//
// Why a hue/saturation/lightness shift is enough: the shipped art is flat two-tone —
// brandBaseHex ground, white glyph. White is unsaturated, so it is skipped and comes
// through untouched, and a pixel that is exactly brandBaseHex lands exactly on the
// preset's hex. Anti-aliased edges, being blends of the two, land between them.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"image"
	"image/color"
	"image/png"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/k-k1/agent-fleet/control-plane/internal/consolepage"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// brandBaseHex is the colour the shipped art is actually drawn in (the icons under
// console/public/brand/, index.html's theme-color, the manifest's theme_color). A preset
// is applied as the DELTA from this colour, which is what keeps the relative shading of
// the art intact — so this constant has to track the art, not taste.
const brandBaseHex = consolepage.DefaultAccent

// brandLabelMax caps AF_BRAND_LABEL. A launcher shows roughly this much before it
// ellipsises, and the label is a prefix precisely so the distinguishing part survives
// the truncation of a narrow browser tab.
const brandLabelMax = 16

// brandGraySat is the saturation below which a pixel counts as ink, not brand colour.
// The glyph is pure white (0) and the art has nothing else desaturated, so anything
// above this is ground to be recoloured.
const brandGraySat = 0.06

// brandPreset is one entry of the palette, and the wire shape the Admin modal draws its
// swatches from — the Console must never carry its own copy of these hexes, or the chip
// and the favicon drift apart.
type brandPreset struct {
	Name string `json:"name"`
	Hex  string `json:"hex"`
}

// brandPalette is the closed set AF_BRAND_COLOR and the Admin modal choose from.
// Deliberately a palette and not a free hex: these are picked to sit at a similar
// saturation/lightness to the base, so every deployment still looks like the same product.
var brandPalette = []brandPreset{
	{"teal", brandBaseHex}, // the shipped art — the default, and a no-op
	{"blue", "#2f6fed"},
	{"violet", "#7c4dff"},
	{"magenta", "#c2447d"},
	{"red", "#d94b4b"},
	{"orange", "#e07a1f"},
	{"green", "#2f9e44"},
	{"slate", "#64748b"},
}

// brandTintedIcons are the console/public/brand/ files served recoloured. The banner and
// the idle artwork are WebP, which the standard library cannot re-encode, so they stay
// as shipped — the icons are what a tab strip and a home screen actually show.
var brandTintedIcons = []string{
	"icon-192.png",
	"icon-512.png",
	"icon-maskable-192.png",
	"icon-maskable-512.png",
	"apple-touch-icon.png",
}

type brandConfig struct {
	colorName string // resolved preset name (always one of brandPalette)
	hex       string // that preset's colour, used for theme-color / theme_color
	label     string // sanitised AF_BRAND_LABEL; empty = the app name is untouched
	// HSL transform from brandBaseHex to hex, applied per pixel.
	hueShift float64
	satScale float64
	lumScale float64
}

// buildBrand resolves a colour preset name and a label into the serving config. A colour
// it does not know is not fatal — it reports ok=false and leaves the shipped teal — so
// neither a typo in the environment nor a hand-edited database row can stop the CP.
func buildBrand(color, label string) (brandConfig, bool) {
	b := brandConfig{colorName: brandPalette[0].Name, hex: brandPalette[0].Hex, satScale: 1, lumScale: 1}
	b.label = sanitizeBrandLabel(label)
	ok := true
	if name := strings.ToLower(strings.TrimSpace(color)); name != "" {
		ok = false
		for _, p := range brandPalette {
			if p.Name == name {
				b.colorName, b.hex, ok = p.Name, p.Hex, true
				break
			}
		}
	}
	bh, bs, bl := hexToHSL(brandBaseHex)
	th, ts, tl := hexToHSL(b.hex)
	b.hueShift = th - bh
	if bs > 0 {
		b.satScale = ts / bs
	}
	if bl > 0 {
		b.lumScale = tl / bl
	}
	return b, ok
}

// newBrandConfig resolves AF_BRAND_COLOR / AF_BRAND_LABEL, saying out loud when the colour
// name is one it does not know — the environment is set by hand, and a silent fallback
// there reads as "the feature does not work".
func newBrandConfig(colorEnv, labelEnv string) brandConfig {
	b, ok := buildBrand(colorEnv, labelEnv)
	if !ok {
		log.Printf("AF_BRAND_COLOR=%q is not a known colour; using %s. Valid: %s",
			colorEnv, b.colorName, strings.Join(brandColorNames(), ", "))
	}
	return b
}

func brandColorNames() []string {
	out := make([]string, 0, len(brandPalette))
	for _, p := range brandPalette {
		out = append(out, p.Name)
	}
	return out
}

// sanitizeBrandLabel makes an operator-supplied string safe to put in a title, an
// attribute and a launcher name: one line, no control characters, bounded length.
func sanitizeBrandLabel(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > brandLabelMax {
		s = strings.TrimSpace(string(r[:brandLabelMax]))
	}
	return s
}

// shellName cuts a name down to what may be written into a shell prompt and a terminal: a small
// ASCII set with no dollar, backtick, backslash, quote or control character, at most 64 bytes.
// A name carrying a letter or digit outside ASCII answers "" rather than a remainder of itself
// ("社内2" must not read as "2"); the caller then has another name to give.
func shellName(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= utf8.RuneSelf:
			if unicode.IsLetter(r) || unicode.IsNumber(r) {
				return ""
			}
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', strings.ContainsRune(" ._:()+-", r):
			b.WriteRune(r)
		}
	}
	out := strings.Join(strings.Fields(b.String()), " ")
	if len(out) > shellNameMax {
		out = out[:shellNameMax]
	}
	return strings.TrimSpace(out)
}

const shellNameMax = 64

// shellURLRe is a Console URL plain enough to print on a terminal. It has no "@", so a base URL
// with credentials in it is never printed.
var shellURLRe = regexp.MustCompile(`^https?://[A-Za-z0-9._~:/\[\]-]+$`)

// shellIdentity is what a Workspace shell calls this deployment: the Console's brand label,
// else its host name, and the Console URL to print. Either is "" when there is nothing to say.
func shellIdentity(label, publicBaseURL string) (deployment, consoleURL string) {
	if len(publicBaseURL) <= 200 && shellURLRe.MatchString(publicBaseURL) {
		consoleURL = publicBaseURL
	}
	if deployment = shellName(label); deployment == "" {
		if u, err := url.Parse(publicBaseURL); err == nil {
			deployment = shellName(u.Hostname())
		}
	}
	return deployment, consoleURL
}

// tinted reports whether the icons and theme colour differ from what ships in the image.
// The empty hex is the ZERO brandConfig — a config literal that never went through
// newBrandConfig (every test that builds one by hand) — and must read as "not branded",
// not as "recolour towards nothing".
func (b brandConfig) tinted() bool { return b.hex != "" && b.hex != brandBaseHex }

// active reports whether anything at all is branded. When false every asset is served
// byte-for-byte as it ships, through the plain FileServer.
func (b brandConfig) active() bool { return b.tinted() || b.label != "" }

// name folds the label into a product/page name. It PREFIXES, because both places the
// name has to survive — a crowded tab strip and a home-screen launcher — truncate the
// end: "[staging] Agent Fle…" still tells you where you are, "Agent Fleet — Co…" does not.
func (b brandConfig) name(s string) string {
	if b.label == "" {
		return s
	}
	return "[" + b.label + "] " + s
}

// --- where the live value comes from ---------------------------------------

// brandSettingKey holds the Admin modal's choice in deployment_setting, as ONE json row
// rather than a column per field. Presence is the decision: a row means the modal owns the
// branding, its absence means AF_BRAND_* does. Split across two rows there would be no way
// to say "no label on a deployment whose environment sets one" — an empty row and a missing
// row read the same through GetSetting.
const brandSettingKey = "brand"

// brandCacheTTL bounds how long a change made straight in the database (not through the
// API, which invalidates) stays invisible. Every asset request resolves the brand, so the
// cache is what keeps that off the database on a page load.
const brandCacheTTL = 30 * time.Second

type brandOverride struct {
	Color string `json:"color"`
	Label string `json:"label"`
}

// brandResolver answers "what is this deployment called and coloured, right now". The
// answer has to be live: an administrator who picks a colour in the modal must not be told
// to restart the Control Plane.
type brandResolver struct {
	env      brandConfig         // AF_BRAND_* — the fallback, and the whole answer without a store
	settings store.SettingsStore // nil in tests and before the store exists

	mu  sync.Mutex
	cur brandConfig
	at  time.Time // zero = nothing cached
}

func newBrandResolver(env brandConfig, settings store.SettingsStore) *brandResolver {
	return &brandResolver{env: env, settings: settings}
}

// get is called on every branded asset request, so it must never block on anything slow.
func (b *brandResolver) get(ctx context.Context) brandConfig {
	if b == nil {
		return brandConfig{} // the zero config is inert: everything serves as shipped
	}
	if b.settings == nil {
		return b.env
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.at.IsZero() && time.Since(b.at) < brandCacheTTL {
		return b.cur
	}
	b.cur, b.at = b.resolve(ctx), time.Now()
	return b.cur
}

// resolve reads the stored override. Any failure — unreadable store, unparsable row,
// unknown colour — falls back to the environment: branding is decoration, and refusing to
// serve the Console over it would not be.
func (b *brandResolver) resolve(ctx context.Context) brandConfig {
	v, err := b.settings.GetSetting(ctx, brandSettingKey)
	if err != nil || strings.TrimSpace(v) == "" {
		return b.env
	}
	var o brandOverride
	if err := json.Unmarshal([]byte(v), &o); err != nil {
		log.Printf("brand: stored setting is not valid JSON (%v); using the environment", err)
		return b.env
	}
	cfg, _ := buildBrand(o.Color, o.Label)
	return cfg
}

// override is what the Admin API stores. A nil o clears the row, handing branding back to
// AF_BRAND_*; either way the cache is dropped so the very next request serves the change.
func (b *brandResolver) override(ctx context.Context, o *brandOverride) error {
	if b == nil || b.settings == nil {
		return errors.New("no settings store")
	}
	var err error
	if o == nil {
		err = b.settings.DeleteSetting(ctx, brandSettingKey)
	} else {
		var j []byte
		if j, err = json.Marshal(o); err == nil {
			err = b.settings.SetSetting(ctx, brandSettingKey, string(j))
		}
	}
	if err != nil {
		return err
	}
	b.mu.Lock()
	b.at = time.Time{}
	b.mu.Unlock()
	return nil
}

// stored reports the override as saved (nil = none), for the Admin modal to show which of
// the two sources is in charge.
func (b *brandResolver) stored(ctx context.Context) *brandOverride {
	if b == nil || b.settings == nil {
		return nil
	}
	v, err := b.settings.GetSetting(ctx, brandSettingKey)
	if err != nil || strings.TrimSpace(v) == "" {
		return nil
	}
	var o brandOverride
	if json.Unmarshal([]byte(v), &o) != nil {
		return nil
	}
	return &o
}

// --- assets ----------------------------------------------------------------

// brandIcons serves the recoloured PNGs. Recolouring a 512×512 icon is milliseconds, but
// it happens on every page load, so the result is cached against the file's identity
// (size+mtime) AND the colour in force — a console rebuild under the same path invalidates
// it, which is what `npm run dev`'s rebuild-in-place needs, and so does an administrator
// picking a different colour in the modal.
type brandIcons struct {
	b   *brandResolver
	dir string // consoleDir

	mu    sync.Mutex
	cache map[string]brandIcon
}

type brandIcon struct {
	key  string
	body []byte
}

func newBrandIcons(b *brandResolver, consoleDir string) *brandIcons {
	return &brandIcons{b: b, dir: consoleDir, cache: map[string]brandIcon{}}
}

func (ic *brandIcons) serve(w http.ResponseWriter, r *http.Request) {
	brand := ic.b.get(r.Context())
	name := path.Base(r.URL.Path)
	full := filepath.Join(ic.dir, "brand", name)
	st, err := os.Stat(full)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	key := fmt.Sprintf("%d-%d-%s", st.Size(), st.ModTime().UnixNano(), brand.colorName)
	ic.mu.Lock()
	hit, ok := ic.cache[name]
	ic.mu.Unlock()
	if !ok || hit.key != key {
		src, err := os.ReadFile(full)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		body, err := brand.tintPNG(src)
		if err != nil {
			// Fail-soft: an icon in a format we cannot re-encode is a wrong colour,
			// not a missing icon.
			log.Printf("brand: %s not recoloured (%v)", name, err)
			body = src
		}
		hit = brandIcon{key: key, body: body}
		ic.mu.Lock()
		ic.cache[name] = hit
		ic.mu.Unlock()
	}
	w.Header().Set("Content-Type", "image/png")
	// Same policy as the FileServer this handler stands in front of: everything outside
	// /assets/ is no-store, so a colour change lands on the next load.
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, r, name, st.ModTime(), bytes.NewReader(hit.body))
}

// tintPNG shifts every saturated pixel from the base hue to the preset's.
func (b brandConfig) tintPNG(src []byte) ([]byte, error) {
	if !b.tinted() {
		return src, nil
	}
	img, err := png.Decode(bytes.NewReader(src))
	if err != nil {
		return nil, err
	}
	bnd := img.Bounds()
	out := image.NewNRGBA(bnd)
	for y := bnd.Min.Y; y < bnd.Max.Y; y++ {
		for x := bnd.Min.X; x < bnd.Max.X; x++ {
			// NRGBA (not RGBA): the maths below is on straight, not
			// alpha-premultiplied, components.
			c := color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
			if c.A != 0 {
				h, s, l := rgbToHSL(c.R, c.G, c.B)
				if s > brandGraySat {
					c.R, c.G, c.B = hslToRGB(
						math.Mod(h+b.hueShift+360, 360),
						clamp01(s*b.satScale),
						clamp01(l*b.lumScale),
					)
				}
			}
			out.SetNRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestCompression}).Encode(&buf, out); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// --- documents -------------------------------------------------------------

// The three places index.html states the brand. Matched by attribute rather than by the
// whole line so ordinary edits to the file (or Vite's build output) do not silently stop
// the rewrite; brandRewriteIndex reports which ones fired and the test asserts all three
// hit the real console/index.html.
var (
	brandTitleRe      = regexp.MustCompile(`(?is)<title>(.*?)</title>`)
	brandThemeColorRe = regexp.MustCompile(`(?i)(<meta\s+name="theme-color"\s+content=")([^"]*)(")`)
	brandAppTitleRe   = regexp.MustCompile(`(?i)(<meta\s+name="apple-mobile-web-app-title"\s+content=")([^"]*)(")`)
)

// rewriteIndexHTML brands the Console shell: the tab title, the PWA theme colour, the iOS
// home-screen name, plus a JSON data block (#af-brand) the app itself reads (src/lib/brand.ts) for
// the titles it sets at run time.
//
// The count is for the caller's drift check — 3 means every anchor was found.
func (b brandConfig) rewriteIndexHTML(src []byte) ([]byte, int) {
	if !b.active() {
		return src, 0
	}
	s := string(src)
	hits := 0
	if m := brandTitleRe.FindStringSubmatchIndex(s); m != nil {
		s = s[:m[2]] + html.EscapeString(b.name(html.UnescapeString(s[m[2]:m[3]]))) + s[m[3]:]
		hits++
	}
	if brandThemeColorRe.MatchString(s) {
		s = brandThemeColorRe.ReplaceAllString(s, "${1}"+b.hex+"${3}")
		hits++
	}
	if m := brandAppTitleRe.FindStringSubmatchIndex(s); m != nil {
		s = s[:m[4]] + html.EscapeString(b.name(html.UnescapeString(s[m[4]:m[5]]))) + s[m[5]:]
		hits++
	}
	if i := strings.LastIndex(s, "</head>"); i >= 0 {
		s = s[:i] + b.bootScript() + s[i:]
	}
	return []byte(s), hits
}

// bootScript hands the branding to the app before the bundle loads, as a JSON data block
// (src/lib/brand.ts reads #af-brand). It is not executable script: the Console's CSP is
// script-src 'self', which would block an inline `window.__AF_BRAND = …` assignment.
// json.Marshal escapes "<", ">" and "&" as unicode escapes, so an operator's label cannot
// close the script element.
func (b brandConfig) bootScript() string {
	j, err := json.Marshal(struct {
		Label string `json:"label"`
		Color string `json:"color"`
		Name  string `json:"name"`
	}{b.label, b.hex, b.name("Agent Fleet")})
	if err != nil {
		return ""
	}
	return `<script type="application/json" id="af-brand">` + string(j) + "</script>\n"
}

// rewriteManifest brands the PWA manifest — the install prompt's name, the launcher's
// short name and the colour Android paints the task switcher with.
//
// background_color is deliberately untouched: it is the neutral splash background the
// app paints before first render, not a brand colour.
func (b brandConfig) rewriteManifest(src []byte) ([]byte, error) {
	if !b.active() {
		return src, nil
	}
	var m map[string]any
	dec := json.NewDecoder(bytes.NewReader(src))
	dec.UseNumber() // a future numeric member must not come back as 1e+06
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	for _, k := range []string{"name", "short_name"} {
		if s, ok := m[k].(string); ok {
			m[k] = b.name(s)
		}
	}
	if _, ok := m["theme_color"].(string); ok {
		m["theme_color"] = b.hex
	}
	return json.Marshal(m)
}

// brandIndexAnchors is how many of index.html's brand anchors rewriteIndexHTML expects to
// find. Fewer means the shell moved a tag out from under the rewrite and the deployment
// is now half-branded — silent unless it is said out loud, hence the log.
const brandIndexAnchors = 3

var brandDriftOnce sync.Once

// serveConsoleIndex writes the Console shell. Unbranded it is http.ServeFile, byte for
// byte what the build produced; branded it is the rewrite above, produced per request
// because the file is served no-store anyway and `npm run dev` rebuilds it in place.
func serveConsoleIndex(w http.ResponseWriter, r *http.Request, cfg config) {
	idx := filepath.Join(cfg.consoleDir, "index.html")
	brand := cfg.brand.get(r.Context())
	if !brand.active() {
		http.ServeFile(w, r, idx)
		return
	}
	src, err := os.ReadFile(idx)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	out, hits := brand.rewriteIndexHTML(src)
	if hits < brandIndexAnchors {
		brandDriftOnce.Do(func() {
			log.Printf("brand: only %d/%d anchors found in index.html — branding is incomplete",
				hits, brandIndexAnchors)
		})
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(out)
}

// serveConsoleManifest writes the PWA manifest with the deployment's name and colour.
func serveConsoleManifest(w http.ResponseWriter, r *http.Request, cfg config) {
	src, err := os.ReadFile(filepath.Join(cfg.consoleDir, "manifest.webmanifest"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	out, err := cfg.brand.get(r.Context()).rewriteManifest(src)
	if err != nil {
		log.Printf("brand: manifest not branded (%v)", err)
		out = src
	}
	w.Header().Set("Content-Type", "application/manifest+json")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(out)
}

// --- colour maths ----------------------------------------------------------

func hexToHSL(hex string) (h, s, l float64) {
	var r, g, bl uint8
	if _, err := fmt.Sscanf(strings.TrimPrefix(hex, "#"), "%02x%02x%02x", &r, &g, &bl); err != nil {
		return 0, 0, 0
	}
	return rgbToHSL(r, g, bl)
}

func rgbToHSL(r8, g8, b8 uint8) (h, s, l float64) {
	r, g, b := float64(r8)/255, float64(g8)/255, float64(b8)/255
	max := math.Max(r, math.Max(g, b))
	min := math.Min(r, math.Min(g, b))
	l = (max + min) / 2
	d := max - min
	if d == 0 {
		return 0, 0, l
	}
	s = d / (1 - math.Abs(2*l-1))
	switch max {
	case r:
		h = math.Mod((g-b)/d, 6)
	case g:
		h = (b-r)/d + 2
	default:
		h = (r-g)/d + 4
	}
	h *= 60
	if h < 0 {
		h += 360
	}
	return h, s, l
}

func hslToRGB(h, s, l float64) (uint8, uint8, uint8) {
	c := (1 - math.Abs(2*l-1)) * s
	x := c * (1 - math.Abs(math.Mod(h/60, 2)-1))
	m := l - c/2
	var r, g, b float64
	switch {
	case h < 60:
		r, g, b = c, x, 0
	case h < 120:
		r, g, b = x, c, 0
	case h < 180:
		r, g, b = 0, c, x
	case h < 240:
		r, g, b = 0, x, c
	case h < 300:
		r, g, b = x, 0, c
	default:
		r, g, b = c, 0, x
	}
	return to8(r + m), to8(g + m), to8(b + m)
}

func to8(v float64) uint8 { return uint8(math.Round(clamp01(v) * 255)) }

func clamp01(v float64) float64 { return math.Max(0, math.Min(1, v)) }
