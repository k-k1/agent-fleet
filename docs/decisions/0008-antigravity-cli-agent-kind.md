# 0008. Take in the Antigravity CLI (`agy`) as a fourth agent kind

English | [日本語](0008-antigravity-cli-agent-kind.ja.md)

- Status: **adopted** (2026-07-20. Implementation started on the Starter/experimental track, aiming at everyday use over the GCP route. The implementation plan is [32](../log/32-agy-agent-kind.md))
- See also: [session.go](../../workspace/agent/internal/sessionx/session.go) (session integration) / [Codex auth](../../workspace/agent/internal/agents/codex/auth.go) (the current device-auth implementation) / [0006-mcp-unified](0006-mcp-unified.md) / [build/04 §4.3](../build/04-agent.md) (formerly HANDOFF §agent kinds)
- Origin: a user request — "look into whether the antigravity cli can be built into Agent-Fleet" (investigated 2026-06-29/30)

## Context

Agent-Fleet already switches between several agent kinds —
**`claude | opencode | codex | shell`** — off a single `kind` (the `switch` in
`startSessionTmux` in `session.go`, a `*_auth.go` per kind, inclusion in the image, the session
kind selector in the Console). The question was whether Google's **Antigravity CLI** (binary
name `agy`) could be added as `kind=agy`.

`agy` is a **terminal agent written in Go** that Google shipped in 2026-05 (the successor to the
old Gemini CLI, which was retired on 2026-06-18). Its TUI explicitly assumes SSH/keyboard
driving, which makes it **structurally the same shape as claude/codex: an interactive agent that
runs on a PTY**. So the existing PTY→tmux→xterm bridge can be reused as is.

- Models: mainly the Gemini family, but **Claude and OSS backends can optionally be selected**.
- Authentication: the system keyring, falling back to Google Sign-In. **When it detects an SSH
  session it shows an authorisation URL to be completed locally** (the same shape as codex's
  device-auth and claude's sign-in URL button). For CI/headless there is `ANTIGRAVITY_TOKEN`.
  Plain API-key authentication has been requested ([Issue #78]).
- Configuration idiom: `AGENTS.md` at the root (prepended to every prompt) and
  `.agents/skills/*.md` (slash commands). → **The existing `WS_NOTES`→`AGENTS.md` seeding in the
  entrypoint applies unchanged.**
- It supports MCP (consistent with the unified MCP direction in [0006](0006-mcp-unified.md)).

## The ToS judgement (the biggest gate)

Having worked through the Anthropic ToS carefully in [0001](0001-self-host-vs-saas.md), we did
the equivalent here. **Conclusion: there is a route that is actually cleaner than claude's.**

Authentication is **the same Google Sign-In at every tier** (device-auth / authorisation URL),
and `agy`'s code **does not depend on the login tier**. So choosing a tier is **an
operational/ToS policy question, not an implementation difference**.

| Route (the BYO login tier) | Used for training | Quota | Fit with self-hosting | Verdict |
|---|---|---|---|---|
| **Company Workspace (Gemini for Business / AI Ultra for Business)** | **not collected** (stated explicitly) | enterprise allowance | company-owned seats — matches the direction in [decisions/0001](0001-self-host-vs-saas.md) | ✅ **recommended** |
| **A GCP project** | **not used** (nothing is stored outside the private environment) | consumption billing | each user brings their own GCP credentials → **GCP ToS** | ✅ **recommended** |
| Personal **AI Pro ($20) / Ultra ($249.99)** | **trained on by default** (opt out by turning off "Gemini Apps Activity") | Pro refreshes every 5h, but there are reports of **a 5h lock after 2h** given `agy`'s heavy compute effort | technically BYO-able, but thin | ⚠ **personal evaluation only** (the same shape as "avoid personal Pro/Max" for claude) |
| Consumer / free | trained on (as above) | **20 req/day/account** (shared across desktop/CLI/SDK) | unfit for production | ⚠ smoke testing only |
| Claude models via `agy` | — | — | additionally bound by **Anthropic's commercial terms** | take care when combining |

**The company Workspace and GCP project routes line up directly with Agent-Fleet's "1 company =
1 deployment, self-hosted, BYO"** ([decisions/0001](0001-self-host-vs-saas.md)) and do not step into the ToS grey
area that killed SaaS. Personal AI Pro passes the same device-auth technically, but on two
counts — **training use (opt-out only) and quota exhaustion** — it is avoided for company use
exactly as claude's personal plans are.
→ **Gate passed. The company Workspace / GCP routes are the recommended premise; the
implementation itself is tier-agnostic.**

## Grounding it in the existing patterns (what gets touched)

The same rut as adding codex/opencode. The footprint is small:

1. **Include it in the image** — `workspace/Dockerfile:86` currently says
   `npm install -g … @openai/codex …`. `agy` is not npm but a **Go binary** from
   `curl -fsSL https://antigravity.google/cli/install.sh | bash`, so add one install line of the
   same shape as claude's (`claude.ai/install.sh`) and add `&& agy --version` to the
   verification line. **This is the only structural difference.**
2. **Launch branch** — add `case "agy":` to the `switch m.Kind` at `session.go:210`. Add a
   `buildAgyProgram`, modelled on `buildCodexProgram`, that starts `agy` in the working
   directory (with resume/model flags where needed). Add `"agy"` to the allowlist at
   `session.go:431`.
3. **Authentication, `agy_auth.go`** — **reuse the device-auth/PTY-scraping machinery from
   `codex_auth.go` almost verbatim**. Catch `agy`'s SSH authorisation URL with `claudeFlow`,
   surface it in the Console, and detect completion by polling. For the state display, use
   `agy`'s login-status query (the equivalent of codex's `login status` needs confirming).
   Credentials are held by `agy` itself in the keyring/home — **outside the encrypted store,
   like claude and codex, so a denylist entry is needed**.
4. **CP routes** — just add `/api/connections/agy/...` (device start/poll, disconnect) via
   `proxyAgentREST`, in the same shape as codex in `control-plane/main.go`.
5. **Console** — add `agy` to the session kind selector and one authentication panel in the
   Connections tab. If the backend API matches codex's shape, the UI is a copy.
6. **AGENTS.md seeding** — include `agy`'s reference path in the entrypoint's
   `WS_NOTES`→`AGENTS.md` copy (it already reads `AGENTS.md` at the project root). The same goes
   for appending the rtk block.

## PoC results (2026-06-30, in a throwaway `agent-fleet/workspace:dev` container)

Done in a throwaway container from the existing image rather than by building one (to avoid
the host OOM risk).

- ✅ **Install works**: `curl -fsSL https://antigravity.google/cli/install.sh | bash` is
  **non-interactive, idempotent and sha512-verified**, installing to `$HOME/.local/bin/agy` (it
  fetches a Cloud Run manifest → a flat native build). `--dir` selects the destination; it skips
  when already present. Fine on Debian 12 / curl / x86_64.
- ❌ **Will not start (on this development host only)**: `agy` hits `CRNGT failed` → SIGABRT
  immediately at startup. The stack is
  `crypto/internal/boring._goboringcrypto_RAND_bytes`. **agy is a Go BoringCrypto (FIPS) build**,
  and the x86 FIPS random module **requires the RDRAND instruction**. This host (AMD Ryzen
  Embedded R2514, bare metal, `detect-virt: none`) **does not advertise rdrand in
  `/proc/cpuinfo`** (suspected kernel mask or BIOS disable) → the self-test aborts.
  `seccomp=unconfined` makes no difference, and because it is a prebuilt binary there is no
  switch to disable FIPS.

  🔴 **Correction (2026-09-07): it CAN be worked around from user space.** Masking the RDRAND
  capability bit out of OpenSSL's CPU detection is enough —
  `OPENSSL_ia32cap='~0x4000000000000000' agy --version` starts and prints `1.1.27` on this
  same host, where the unmasked command still aborts. `GOFIPS=0` and `GODEBUG=fips140=off` do
  nothing (both still abort), which is why the original conclusion looked right. The mask only
  stops the hardware RNG being used; entropy then comes from the kernel as usual. This
  unblocks running agy on this development host — it does NOT change the deployment
  requirement below, which is about running agy as shipped rather than with a mask. (The
  hands-on gap this note reopens is still real: `agy models` here answers "Please sign in", so
  interaction/auth/resume remain unverified on this host for want of a login, not a CPU.)

→ **A new deployment requirement: a host running agy must have RDRAND enabled** (most cloud VMs
and current CPUs do; this development host does not). This is not a defect specific to
agy or Agent-Fleet; it is a property of FIPS builds. **On this development host we cannot reach
hands-on verification of interaction, authentication or resume**, so the following was re-run on
a host with RDRAND.

🔴 **Correction (2026-09-07): as a requirement on Agent Fleet, this is lifted.** Running agy as
shipped still needs RDRAND, but AF now supports such a host by applying the mask (see "Supporting
hosts without RDRAND" below). The hands-on gap is closed too.

## Second PoC (2026-07-20, on an RDRAND-enabled host = a workspace container on WSL2 / Ryzen 7 PRO 8840HS)

The follow-up action "re-run the PoC on an RDRAND-enabled host" was carried out. On a host whose
`/proc/cpuinfo` advertises `rdrand`/`rdseed`, **everything from startup through authentication to
non-interactive execution ran to completion** (v1.1.4).

- ✅ **Starts**: `install.sh` → `~/.local/bin/agy`, `agy --version` fine. `CRNGT failed` did not
  reproduce. **The RDRAND requirement is confirmed from both sides** (no problem on an enabled
  host; the deployment requirement in 0008 is sound).
- ✅ **The in-container authentication flow completes** (in an environment with no keyring):
  starting the TUI offers "1. Google OAuth / 2. Use a Google Cloud project"; choosing OAuth
  **prints an authorisation URL and an authorisation-code paste prompt in the terminal** (PKCE,
  `redirect_uri=antigravity.google/oauth-callback`). Feeding the code in with tmux `send-keys`
  completes it = **Console integration works with the same PTY scraping as codex's device-auth**.
  The GCP project route exists as option 2 of the same selector.
- **First-run onboarding** (the sequence of screens `agy_auth.go` has to scrape through): colour
  scheme selection → ToS + **an opt-in for Interactions data collection (on by default, can be
  toggled off in the TUI**; turned off for this run) → the workspace trust prompt (Yes/No) → the
  main screen.
- **Where credentials persist**: with no keyring, in
  **`~/.gemini/antigravity-cli/antigravity-oauth-token` (plaintext, under home)** → like
  claude/codex this is **outside the encrypted store, so a denylist entry is required**.
  Since the unified Google sign-in (measured on 1.6.4) a new sign-in writes
  `antigravity-oauth-token-unified` beside it instead, plus an empty
  `antigravity-oauth-token-unified-session` that makes agy read that file; a login made before
  keeps the old name. The sign-in also asks for a plan before it writes anything
  (`agy/token_files.go`, `agy/loginplan.go`).
- **Querying login state**: there is no dedicated subcommand. When unauthenticated, `agy models`
  returns a "Please sign in" error, so **that serves as the `login status` equivalent**.
- ✅ **Non-interactive execution**: `agy -p "<prompt>"` replies normally (default Gemini 3.5
  Flash (Medium)).
- **The model list** (a personal Google account on Starter Quota): Gemini 3.5 Flash
  (Low/Medium/High), Gemini 3.1 Pro (Low/High), **Claude Sonnet 4.6 / Opus 4.6 (Thinking)**,
  GPT-OSS 120B.

## Starter Quota measurements and the adoption call (added 2026-07-20)

We looked at whether it can be adopted as a fourth kind while staying on a personal Google
account (display name **Antigravity Starter Quota** = the free consumer tier). Measurements from
the TUI's `/usage` showed that **the quota regime has changed since this ADR's first edition was
researched** (20 req/day, 5h refresh).

- **It is now weekly and per model group**: two pools — "the Gemini family (Flash/Pro shared)"
  and "the Claude/GPT family (Opus 4.6 / Sonnet 4.6 / GPT-OSS 120B shared)" — **each with a
  weekly cap**, consumed **in proportion to token cost** (per the wording in `/usage`). Measured:
  one tiny `-p` call consumed about 1% of the Gemini pool → **the Starter weekly pool is worth
  roughly 100 tiny prompts**. A real agent task (with repository context) should be expected to
  consume several percent each.
- **The quota is shared with the same account's other Google agent surfaces** (Antigravity IDE,
  Jules, Code Assist, etc. — a unified wallet, consistent with the reported 2026-04 quota
  changes). It is not a CLI-only allowance.
- **`/usage` can be scraped from the PTY** → the remaining percentage can be shown in the
  Console's Connections panel.
- Operational findings: **`/logout` exists** (which settles how to log out). **The resume unit is
  a conversation UUID.** `--continue` takes the last conversation for the cwd
  (`cache/last_conversations.json` is **a cwd→conversation-ID map**), `--conversation <ID>`
  resumes explicitly, and the list comes from `conversation_summaries.db` (SQLite, readable in
  plaintext) or the TUI's `/resume`. **Mapping to a slot sid works either way: "automatic via
  `--continue` if each slot has its own working directory", or "store the ID on the CP side".**
- **There is no structured output in this version**: v1.1.4's flags have no `--output-format`
  (the first edition's note appears to describe an older version or an unimplemented feature).
  `-p` produces plain text only.
  → **Terminal (CLI) (tmux/PTY) is the only possible execution method.** A Managed method driven
  by an event stream, as with codex/opencode, cannot be built today. It sits alongside claude.

**Added 2026-07-20 (re-evaluating the three paid personal plans)**: of the grounds for the first
edition's blanket "personal AI Pro is evaluation only", **the quota half can be resolved on
current plans**. Today there is AI Plus $4.99 / AI Pro $19.99 / AI Ultra $100 (5× Pro) / AI Ultra
$200 (20×), and the paid plans are compute-based with **a 5-hour refresh plus a weekly cap**;
Pro and above **can top up credits**, so exhaustion does not immediately halt operations. **The
ToS side, however, stands as first judged**: every consumer plan is limited to personal accounts
(they cannot join a Workspace), and exclusion from training remains opt-out even when paid.
→ **Everyday use on a personal deployment can work on AI Pro (to be measured). Everyday use on a
company deployment remains the company Workspace / GCP project routes only.** The detailed
comparison table is in [32 §comparison of AI subscription routes](../log/32-agy-agent-kind.md).

**Confirmed by measurement the same day**: on real AI Pro hardware, the same real task consumed
6.01% of the weekly pool on Starter versus **0.22% on Pro (a pool ≈27× larger, ≈455 real tasks
per week)**; the Claude family came to ≈81 real tasks per week; and `/usage` gains a 5h-window
bar. **Everyday use on a personal deployment works on AI Pro (measured and settled).** The
figures are in [32 §Track D-4 measurements](../log/32-agy-agent-kind.md). The verdict for company
deployments is unchanged.

**Verdict: `kind=agy` is worth adopting, but on Starter Quota it will not be an everyday driver
alongside claude/codex/opencode.**

| Aspect | Assessment |
|---|---|
| Technical integration (auth scraping, tmux, resume, AGENTS.md, MCP) | ✅ all of it works (Terminal method only) |
| Starter volume | ❌ a tiny weekly pool, shared with the IDE and Jules. Everyday use exhausts it in a few tasks |
| Starter ToS | ⚠ personal evaluation only, as first judged (unfit for company use even with training opted out) |
| Where it sits | **A supporting slot**: because the Claude/GPT pool is separate, it suits "a Gemini/Claude second opinion a few times a week", and verifying the integration |

→ **A personal deployment (the WSL quick-start line) can adopt it on Starter as an
"experimental, supporting agent".** Everyday adoption on a company deployment presupposes **the
Workspace / GCP routes** (the first edition's judgement stands).

## M1 integration results (added 2026-07-20)

Tracks A/B/C were merged and **M1's exit criteria (driving the Console contract's API on real
hardware: create, converse, resume, logout, the authentication flow, the four `/usage` bars, and
no RDRAND exposure) passed on real hardware** — details in
[32 §integration and the M1 E2E results](../log/32-agy-agent-kind.md). E2E found and fixed one
integration bug: **the v1.1.4 TUI only flushes the resume unit (the cwd→conversation map) on a
graceful exit** (the Track D observation that "it writes on the first prompt" was an artefact of
`-p` exiting the process immediately). The fix is a dead-side capture in WireLive plus
`agents.GracefulStopper` on halt (send `/exit`, wait, then kill). This finding overrides the body
text above as the operating condition for "the resume unit is a conversation UUID".

## Supporting hosts without RDRAND (decided 2026-09-07)

The correction above established that agy starts once the mask is applied, but the product went
on hiding the kind outright in `internal/hostcaps`. **It worked by hand and was unusable from the
product** — that contradiction is resolved here, on the strength of the following measurements.

### What is actually broken (measured on this development host)

"No RDRAND" was not accurate. **The instruction is there. It is broken.**

- `CPUID.1:ECX` bit 30 says **RDRAND=1** (measured with `__get_cpuid`). So a library doing its own
  CPU detection — BoringCrypto among them — reaches for the instruction.
- That instruction **returns `0xffffffffffffffff` every time, and claims success (CF=1)** (five
  consecutive calls measured). It is the AMD RDRAND errata, and it is **why the kernel drops
  rdrand from the flags in `/proc/cpuinfo`** while leaving CPUID alone.
- `CRNGT` is the continuous RNG self-test, which rejects a block equal to the previous one. Fed a
  constant it fires on the first call and the module aborts. **The self-test is doing its job**;
  the broken part is the entropy source.

→ So the mask is less "switching the FIPS path off" than **telling OpenSSL's detection what the
kernel already tells every other consumer on this host: that instruction cannot be trusted**.
Randomness then comes from the kernel CSPRNG, which is better than being handed a constant.

### Decision

**On x86 hosts whose kernel has withdrawn RDRAND, and only there, every agy child process runs
with `OPENSSL_ia32cap=~0x4000000000000000`.**

- **Self-limiting**: a host whose `/proc/cpuinfo` advertises rdrand never gets the mask, so **no
  deployment where agy runs today changes behaviour**. All the mask changes is "does not run" into
  "runs".
- **Not silent**: one line in the Agent's log, `rdrand_masked: true` on the agy entry of
  `GET /connections`, and the Console's agy card states that randomness comes from the kernel
  rather than the FIPS build's hardware source.
- **Refusable**: a tenant for whom the FIPS module's own entropy path is a requirement sets
  `AF_AGY_RDRAND_MASK=0`; nothing is masked and the kind stays hidden with `reason="no_rdrand"` as
  before. **Whether a deployment with that requirement belongs on a host of this class is a
  separate question** — this is a machine whose FIPS entropy source is broken, not one that is
  FIPS or not depending on the mask.
- **"It works" is measured, not assumed**: on a host that needs the mask, hostcaps runs
  `agy --version` behind it once (~0.2s, cached for the process lifetime) and reports
  supported=true **only if that succeeds**. Should a future agy build reach the instruction by
  another route, the kind goes back to being hidden instead of dying in front of the user.

### Implementation (every path the mask has to reach)

Built in one place (`internal/hostcaps.AgyRDRANDMask`) and distributed through
`internal/agents/agy/fips.go`. **A missed path does not degrade, it SIGABRTs**, so covering all of
them is the requirement itself.

| Path | How it is passed |
|------|------------------|
| Login flow (`auth.go`), the `/usage` and `/context` scrapes, `agy models` | `cmd.Env` |
| The tmux pane (`BuildLaunch` in `agy.go`) | `LaunchPlan.Env` → `tmux new-session -e`. Never a prefix on the program string: that lands in cmdline and is lost to an `AGENT_AGY_CMD` override |
| The assistant chat's `-p` turns and one-shots (`chatx/chat_providers.go`) | `cmd.Env` |
| The image-generation provider (`internal/imagegen/agy.go`, [0069](0069-image-generation-providers.md)) | `cmd.Env`, alongside its isolated HOME (it started with a local copy of the literal and was moved onto the seam by this decision) |
| The tool-version probe (`env_tool_versions.go`) | `toolSpec.Env` |
| entrypoint's `agy_effective_version` and the image build's `--version` check | per-invocation env (never exported) |

### Verified on real hardware (this development host, with the mask)

- `agy --version` → 1.1.27, `agy models` → a real 14-entry catalogue.
- `TestDriftAgyModelsCatalog` (`drift` tag) passes **through the product's own `agy.Models()`**.
- `TestDriftAgyPaneMode` (same) passes for **both default and plan mode, launching the real agy in
  a real tmux pane** — i.e. a session genuinely comes up.
- Negative control: with `AF_AGY_RDRAND_MASK=0`, `BuildLaunch` refuses again with `no_rdrand`.
- The tool-version row went from `(取得失敗)` to `1.1.27`. As a side effect **entrypoint can now
  see the disagreement between the pin (1.1.26) and the binary on disk (1.1.27)** — on this host it
  fell back to the marker, so self-update drift was invisible in the first place.

### What is left

- **`agy` typed by hand in a shell pane still aborts.** The decision covers the product's spawn
  paths; exporting the mask into the login shell would reach every process, not just agy.
- ~~agy's MCP config has no drift test like the other kinds~~ → **it has one now**
  (`TestDriftAgyMatchesMCPAdd`; the single reason it lacked one — "agy will not start on this
  host" — is gone). Writing it turned one thing up: **`agy mcp add` spells an http server
  `serverUrl` where af writes `url`**. Both are read today (measured), so af depends on an
  ALIAS, and if that alias is ever dropped every remote MCP server af registers for agy
  **disappears with no error anywhere** — measured, it becomes a row reading
  `afdriftremote  stdio  enabled` with an empty command. The test pins both halves: the CLI's
  own spelling, and that af's is still read.

## Open questions

- **Per-user login for the GCP project route** (whether `gcloud` integration is needed, and the
  shape of credentials passed by env). Option 2 of the TUI selector has not been exercised.
- ~~Whether the image installs it as root or into home~~ → **settled on root install in Track B**
  (`--dir /usr/local/bin` plus `AGY_CLI_DISABLE_AUTO_UPDATE=true` to suppress self-update.
  ⚠️ Only the value `true` works — `1` is ignored. docs/32 §(self-update) / docs/70 §70.14.9).
- ~~Whether a Managed execution method is possible waits on `agy` shipping structured output~~ →
  `--output-format stream-json` exists now, but print mode cannot ask for a permission, so a
  Managed method would run on preset permissions only. Reassessment: #2155.
- Driving agy through its local connect-RPC (step status, answering approvals, real interrupt) is
  **not possible from outside agy on 1.3.5**: every method needs a per-launch CSRF token that is
  neither settable nor handed to any child af controls (MCP servers, hooks; sidecars are disabled in
  the CLI). Measurements: docs/32 §(local RPC, #1079). Hooks do carry the conversation id and a
  `Stop` signal: #2156.
- L2 E2E including the CP and a browser (`e2e/`) has to happen separately on a host with docker
  (this container has none).

## Decision (proposed)

**Add `kind=agy` as a fourth agent kind.** The ToS gate is passed via the GCP project route. The
implementation rides the rut of adding codex (a launch branch, an `agy_auth.go` reusing
device-auth, a CP proxy, a Console panel), and the only structural difference is that the image
brings it in with `install.sh` rather than npm. **The PoC confirmed installation, but agy's FIPS
build requires RDRAND and will not start on this development host** (above). The deployment
documentation must state the RDRAND requirement (**lifted 2026-09-07** — see "Supporting hosts
without RDRAND"). **Added 2026-07-20: the second PoC on an
RDRAND-enabled host is complete** (see "Second PoC" — startup, OAuth authentication and
non-interactive `-p` all verified on real hardware). **Next action = implement in stages while
closing the remaining open questions (the GCP route, logout, the resume unit).**

[Issue #78]: https://github.com/google-antigravity/antigravity-cli/issues/78
