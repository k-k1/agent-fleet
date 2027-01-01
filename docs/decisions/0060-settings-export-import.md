# 0060. Settings export/import is one bundle of "sections that contain no secrets", and importing only adds

English | [日本語](0060-settings-export-import.ja.md)

- Status: **adopted and implemented** (2026-08-26). The design and the background are in [docs/79](../log/79-settings-export-import.md).
- See also: [0022-agent-memory-management.md](0022-agent-memory-management.md) (the precedent for taking things between environments. Memory has its own format and is not in this bundle) /
  [0042-user-instructions.md](0042-user-instructions.md) ("instructions to the agent", one of the three layers carried) /
  [0036-working-sets.md](0036-working-sets.md) (the representative example of accumulated data riding on ui-prefs)

## Context

It began with "I want to export/import the SSM settings". Registering SSM entries is heavy manual
input, and it gets re-entered every time someone moves environment. But what they want to move is not
SSM — it is **their environment**, of which SSM is one part. Adding a button per feature means one more
every time a request of the same shape arrives, and the file formats scatter.

## Decision

### 1. One JSON (`kind: "agent-fleet-settings"` / `version` / `sections`)

A collection of sections. What travels for now is **personal settings (ui-prefs) / AWS SSM /
instructions to the agent**. Environment variables, MCP definitions and internal repository
registrations ride later by adding a section.

**Versions are not forward compatible.** An unknown `version` is refused rather than read. Pretending
to read part of it removes the user's means of confirming what did and did not go in.

### 2. Secrets are always excluded

Connections (Git / agent / AWS / chat tokens and API keys) are not included. On the other side you sign
in again.

**Why:** this file gets treated casually, as "a settings file" (emailed, pasted into chat, committed to
a repository). If even one secret is in it, that casualness becomes the leak path itself. **Excluding
is not the default — excluding is all it does**: if a single checkbox could include them, the accident
would not be "I forgot to untick it" but "I forgot that I had included them".

As a side benefit the bundle becomes **something you can hand to a person** (distributing a team's whole
set of SSM registrations becomes possible).

### 3. A host references a profile by "display name", not by id

The CP's ids differ per environment, so carrying an id always requires re-pointing on import. The
display name is also the raw material of the profile name in `~/.aws`, i.e. a natural key, so
**the format itself removes the id problem**.

### 4. Importing only adds; it never rewrites what exists

Profiles are matched against existing ones by display name and hosts by alias plus instance id, and a
match is skipped with the reason shown. When the name matches but the contents differ, the Console
cannot judge which is correct, and overwriting is rarely the right answer. Damaging an existing
environment during a settings transfer is not worth it.

### 5. Personal settings are **layered**. Do not crush accumulated data with an empty value

ui-prefs PUTs the whole state and the last writer wins. On 2026-08-18 that property combined with a
silent failure in hydrate to cause **an incident where every device's learned reply suggestions were
erased**. An import is an operation that writes a blob from elsewhere in one go, so implementing it
naively would open the same hole again.

- Keep only values under known keys whose shape matches the default (`sanitizeImportedPrefs`).
- Layer them onto the current values. Accumulating keys are **not overwritten by an empty value**, and
  objects are **added to** (`mergeImportedPrefs`).

### 6. Zero server-side changes (contained in the front end)

Every REST endpoint needed (`api/env/ui-prefs`, `api/ssm/*`, `api/user-notes`) already exists. Adding a
new one requires entries in both the CP's proxy allowlist and the Agent, and we keep repeating the
accident of adding only one and getting a 404.

**The price:** there is no atomicity (a host can fail after a profile was created). Since importing
"only adds and skips what exists", **importing the same file again brings in the remainder** — we
judged idempotency to be enough.

## Options discarded

- **Put export/import only on the SSM tab (the minimum).** Fast, but the next request means rebuilding
  the format. Building the container first is cheaper.
- **Allow secrets to be included via an explicit checkbox.** Convenient for "a complete move of my own
  environment", but it changes the file's nature from "something you can hand over" to "something you
  must not", and **the two are indistinguishable by sight**. We do not create a state where files with
  and without secrets coexist under the same name.
- **Add a bulk import API to the CP to make it atomic.** Not worth adding one more instance of the
  known accident path (double registration in the allowlist) when idempotent re-import already suffices.
- **Have an import overwrite what exists / let the user pick per difference.** The former is
  destructive; the latter becomes a diff UI over three layers and dozens of items. Excessive for a
  transfer tool.
- **PUT ui-prefs as they are (the most straightforward implementation).** A re-run of the incident
  (decision 5).

## Addendum (2026-10-30) — reading a laptop's `~/.aws/config` (#3010)

Members named retyping their AWS profiles one by one as what kept them from moving to Agent Fleet. This bundle reads
only what Agent Fleet wrote, so it does nothing for someone coming from their own machine. **The native format is
added as a source; the sink stays the existing import planner (`planSsmImport`).**

1. **Read the file as the AWS CLI does**: configparser's strict mode (a repeated section or key fails the whole file,
   an indented line continues the previous value, `[DEFAULT]` applies to every section) and botocore's section
   mapping. Read differently, a setup that works on the laptop becomes a different one in Settings.
2. **Create nothing that runs as someone else.** Only complete SSO profiles and one-hop role chains from them are
   created. A profile that also carries keys or a `credential_process` is not importable; it is never turned into
   an SSO profile by dropping the keys.
3. **Check values against the Agent's allowlists**, which are stricter than the CP's minimum. The Agent quotes a
   refused value in its sync log, so a key on a continuation line could leak there. Reasons name keys and lines only.
4. **Join an existing row only when the sign-in is shown to be the same**: the source is in the file with equal
   coordinates, or the member picked it in the preview (labelled as not verified). Never by name alone.
5. **Re-read the current list before writing, and send nothing if it cannot be read.** `api()` returns a failure as
   an error body and the CP has no unique constraint on labels, so going on would create everything twice. The
   bundle import now uses the same executor (`ssmImportExec.ts`).

Decision 6 (no server change) holds: the file is read in the browser and only per-row fields go to the existing
`POST api/ssm/profiles`. Concurrent imports from two places are not de-duplicated (that would need a CP unique
constraint). Procedure and the remaining phases (`~/.ssh/config`, gcloud, export):
[docs/79 §9](../log/79-settings-export-import.md#9-手元の-awsconfig-を読む3010).

## Addendum (2026-10-30) — reading gcloud configurations (#3017 part 2)

For the same reason as `~/.aws/config`, a gcloud configuration file (`~/.config/gcloud/configurations/config_<name>`)
becomes a source. **The sink stays the CP's existing CRUD (`api/gcp/profiles`).** No new REST endpoint.

1. **Create only what the CP accepts.** Login method Google, a project id by the CP's own regexes, impersonation of
   one service account. A configuration whose `core/account` is a service account is not imported: it cannot sign in
   without a key.
2. **Settings that change who signs in or where requests go are refused with a reason, not dropped.** Auth overrides
   under `auth/`, a delegation chain, a proxy, endpoint overrides, a universe domain. Creating without them would
   point the profile at something other than what the laptop's configuration does.
3. **Never touch credentials.** The credentials DB, ADC and key files are not read, and a path or token file named in
   a configuration is neither shown nor sent. A reason names a known key and a line, nothing else.
4. Re-read the current list before writing and send nothing when it cannot be read (the executor rule of decision 5).

Decision 6 holds. Procedure: [docs/79 §9.4](../log/79-settings-export-import.md#94-gcloud-の構成を読む3017-第-2-部2026-10-30).

## Addendum (2026-10-30) — reading a laptop's `~/.ssh/config` for SSM hosts (#3017, part 1)

The same source/sink split: `~/.ssh/config` is read in the browser, the sink is `planSsmImport` and the existing
`POST api/ssm/hosts`. What differs from the AWS file is that an entry is **not a record**.

1. **A tunnel becomes a shell, and the preview says so.** The usual entry is an SSH session over an SSM tunnel
   (`AWS-StartSSHSession`); an Agent Fleet host is an `aws ssm start-session` shell with no SSH user, key or port.
   Only that document is accepted, every created row is labelled as converted, and `User` / `IdentityFile` / `Port`
   and the like are named as not carried over.
2. **Read ssh_config(5) as OpenSSH does.** The first value per keyword wins across all matching blocks, so a host is
   importable only when its `ProxyCommand` (and `HostName` when `%h` needs it) is the first value and comes from a
   block naming the host exactly. A value inherited from a pattern, or following a `Match` that sets a deciding
   keyword or any `Include`, is refused rather than guessed.
3. **A `ProxyCommand` is data, never a program.** It is not executed, not kept past the reader, not shown and not
   sent; it is accepted only as an exact static grammar (`aws ssm start-session` with a fixed option set), and a
   reason names no part of it.
4. **The AWS profile comes from Settings, by AWS name** (the Phase 1 name conversion), or from the member's pick.

No server change and no new endpoint. Procedure: [docs/79 §9.5](../log/79-settings-export-import.md).

## Addendum (2026-10-30) — exporting Settings AWS profiles as `~/.aws/config` (#3017, part 3)

The reverse direction is built from allowed fields only, never by concatenating stored values: the CP checks an SSO
profile's fields more loosely than the Agent does, so a stored value may hold what an INI reader takes for a new key
or section. A renderer checks every value against the Agent's allowlists, applies the Agent's own rules about which
rows are exported (reserved `default`, name collisions leave out both sides, an SSO row needs an account and a role,
a role row needs an exported source), reports each left-out row with a reason that names a field and never a value,
and refuses to produce text whose lines are not of the shapes it writes. The result is "what Agent Fleet can
express", not the inverse of an import, so it is offered as a fragment to merge by hand under a name that cannot be
mistaken for `~/.aws/config`. Still no server change. The sso-session name is decided in one function, so sign-ins
that several profiles share (a later decision) change the export in one place.

## Note 2027-01-02: format version 2, and no more add-only for settings ([0160](0160-settings-links-backup-assistant.md) decisions 8 and 9)

`version` is 2: it adds learned data as a part of its own, workspace settings, notification choices, and the names of parts that
could not be read. Version 1 files are still read. An import no longer applies a section as a whole: it shows each difference and
writes the ticked ones through the Agent's restore route. Cloud profiles are still only added. Decision 2 (no secrets) stands.
