#!/usr/bin/env python3
"""Turn Trivy / govulncheck JSON into the vulnerability-tracking issue body, or into the
release-gate verdict.

    vuln-scan-report.py --release 0.40.0 --out body.md \
        --trivy 'control-plane image=cp.json' --govulncheck 'af-cp=cp-bin.json' ...
    vuln-scan-report.py --accept deploy/release/vuln-accepted.tsv --out summary.md \
        --trivy 'workspace image=ws.json' --govulncheck 'af-cp=cp-bin.json' ...

A LABEL may end in `@<arch>` (`'control-plane image@arm64=cp.json'`): the same target scanned
on several architectures becomes one section, a finding on more than one is one row, and the
Arch column names them.

Prints `fixable=<n>` on stdout (the workflow appends it to $GITHUB_OUTPUT). The body goes
to --out and is a pure function of the inputs: no timestamp, no run URL, so a re-scan that
finds the same things produces the same bytes and the issue is not rewritten.

What counts as a finding ("fixable HIGH/CRITICAL"):
  - Trivy: Severity is HIGH or CRITICAL and FixedVersion is non-empty. The scan also
    passes --ignore-unfixed; the filter is repeated here so the verdict does not depend
    on a flag.
  - govulncheck -mode=binary: every finding with a fixed_version. The Go vulnerability
    database carries no severity, so there is nothing to grade; binary mode only reports
    vulnerable symbols present in the binary.

Exit status: 0 = report written (zero or more findings), 2 = an input is missing, empty or
not the scanner's output. An input that cannot be read is never "clean": a scanner that
failed to run must not close the tracking issue.

Gate mode (--accept, release-gate.yml): the same findings, judged before publish against a
reviewed accept list. A finding blocks when it is not on the list, or when its row's
review-by date has passed; a `rebuild` row that is not on the list does not block (an unpinned
Debian package: the next build picks up the fix once the archive or the base image carries
it, and the post-publish scan tracks it). Every row goes
to --out (the job summary), and stdout gets `fixable=<n>` and `blocking=<n>`. Exit 1 = at least
one blocking finding, 2 = an input or the accept list is missing or malformed: a gate that could
not judge has not passed.
"""
import argparse
import datetime
import json
import re
import sys

MARKER = "<!-- af-image-vuln-scan -->"
SEVERITIES = ("CRITICAL", "HIGH")
# An issue body is limited to 65536 characters. Rows are added until BODY_BUDGET is reached,
# each cell is capped, and the rest is left to the run's artifact; the total count in the
# text above the tables is never reduced.
BODY_BUDGET = 52000
MAX_ROWS_PER_TARGET = 40
MAX_CELL = 100
MAX_FIXED_VERSIONS = 4
DOC_URL = "https://github.com/k-k1/agent-fleet/blob/main/docs/build/94-patch-release.md"
ACCEPT_HEADER = ("id", "package", "where", "reason", "issue", "review_by")


class InputError(Exception):
    pass


def load_json(path):
    try:
        with open(path, encoding="utf-8") as f:
            text = f.read()
    except OSError as e:
        raise InputError(f"{path}: {e.strerror}")
    if not text.strip():
        raise InputError(f"{path}: empty")
    return text


def pinned_packages(dockerfile):
    """Debian packages the workspace Dockerfile pins (`pkg=${ARG}` lines of an apt install)."""
    try:
        with open(dockerfile, encoding="utf-8") as f:
            text = f.read()
    except OSError as e:
        raise InputError(f"{dockerfile}: {e.strerror}")
    pins = set(re.findall(r'^\s*"?([a-z][a-z0-9.+-]*)=\$\{?[A-Z][A-Z0-9_]*\}?"?\s*\\?\s*$', text, re.M))
    if not pins:
        raise InputError(f"{dockerfile}: no pinned packages found (the pattern is stale?)")
    return pins


def parse_trivy(path, pinned=frozenset(), gate=False):
    """Rows (id, severity, package, installed, fixed, remedy, where) from a `trivy -f json` file.

    With gate=True each row also carries its aliases (none for Trivy), and `where` is the place
    the accept list names: `os` for a Debian package, else the package's own path when Trivy
    gives one (every npm copy shares the target `Node.js`) and the target otherwise.
    """
    try:
        doc = json.loads(load_json(path))
    except json.JSONDecodeError as e:
        raise InputError(f"{path}: not JSON ({e.msg})")
    # Trivy leaves out `Results` when nothing was found, so SchemaVersion is what proves
    # the file is a Trivy report at all.
    if not isinstance(doc, dict) or "SchemaVersion" not in doc:
        raise InputError(f"{path}: not a Trivy report (no SchemaVersion)")
    # A report that never looked at the OS packages (no dpkg database found, an unsupported
    # layout) has no findings for the wrong reason. Every target here is a Debian
    # filesystem, so an os-pkgs result and the detected OS must be there to call it a scan.
    if not (doc.get("Metadata") or {}).get("OS", {}).get("Family"):
        raise InputError(f"{path}: Trivy detected no OS, so no packages were inspected")
    # A report of the right shape with a field of the wrong type would otherwise read as "no
    # findings" (`{} or []`): every list and object the loop reads is checked first.
    # Absent is allowed (Trivy omits an empty list); present must be a list, null included.
    results = doc.get("Results", [])
    if not isinstance(results, list) or not all(isinstance(r, dict) for r in results):
        raise InputError(f"{path}: Trivy Results is not a list of objects")
    for r in results:
        vulns = r.get("Vulnerabilities", [])
        if not isinstance(vulns, list) or not all(isinstance(v, dict) for v in vulns):
            raise InputError(f"{path}: Trivy Vulnerabilities of {r.get('Target')!r} is not a list of objects")
        if not isinstance(r.get("Target", ""), str):
            raise InputError(f"{path}: a Trivy Target is not a string")
        # Trivy omits an empty field (omitempty), so a field that is present is a string, never
        # null; an absent FixedVersion is "no fix", a null one is not Trivy's output. The id,
        # package and severity are always there, and the verdict needs every one of them.
        for v in vulns or []:
            for k in ("VulnerabilityID", "PkgName", "Severity", "InstalledVersion", "FixedVersion", "PkgPath"):
                if k in v and not isinstance(v[k], str):
                    raise InputError(f"{path}: Trivy {k} of {v.get('VulnerabilityID')!r} is not a string")
            if not all(v.get(k) for k in ("VulnerabilityID", "PkgName", "Severity")):
                raise InputError(f"{path}: a Trivy finding without VulnerabilityID, PkgName or Severity")
    if not any(r.get("Class") == "os-pkgs" for r in results):
        raise InputError(f"{path}: Trivy report has no os-pkgs result")
    rows = []
    for res in results:
        # OS packages can be cured by Debian archive fixes or a base image refresh. A language
        # package is a pin to bump: a Go module, an npm package, a third-party tool's own runtime,
        # or the Go standard library of our own binaries (the build stage is pinned by GO_VERSION,
        # so a rebuild keeps the same Go).
        target = res.get("Target", "?")
        is_os = res.get("Class") == "os-pkgs"
        for v in res.get("Vulnerabilities") or []:
            sev = v.get("Severity")
            fixed = (v.get("FixedVersion") or "").strip()
            if sev not in SEVERITIES or not fixed:
                continue
            # An OS package the Dockerfile pins to an exact version is not moved by a
            # rebuild: it installs the same pinned (vulnerable) build.
            pinned_os = is_os and v.get("PkgName") in pinned
            row = (v.get("VulnerabilityID", "?"), sev, v.get("PkgName", "?"),
                   v.get("InstalledVersion", "?"), fixed,
                   "rebuild" if is_os and not pinned_os else "bump",
                   "" if is_os else target)
            if gate:
                if not isinstance(row[0], str) or not row[0] or not isinstance(row[2], str) or not row[2]:
                    raise InputError(f"{path}: a Trivy finding without a VulnerabilityID or PkgName")
                row = row[:6] + ("os" if is_os else (v.get("PkgPath") or target), ())
            rows.append(row)
    return rows


def parse_govulncheck(path, gate=False):
    """Rows from `govulncheck -mode=binary -format json`, a stream of JSON objects.

    With gate=True the id is the bare GO- id and the row carries every alias of it, so the
    accept list can name either; `where` is left empty for the caller (the binary's label).
    """
    text = load_json(path)
    dec = json.JSONDecoder()
    msgs, i = [], 0
    try:
        while i < len(text):
            while i < len(text) and text[i].isspace():
                i += 1
            if i >= len(text):
                break
            obj, i = dec.raw_decode(text, i)
            msgs.append(obj)
    except json.JSONDecodeError as e:
        raise InputError(f"{path}: not JSON ({e.msg})")
    cfg = next((m["config"] for m in msgs if isinstance(m, dict) and "config" in m), None)
    if cfg is None or cfg.get("scan_mode") != "binary":
        raise InputError(f"{path}: not govulncheck -mode=binary output (no binary config message)")
    # The SBOM message is emitted once the binary has been read; a stream that stops at
    # config/progress inspected nothing. Every Go binary carries the stdlib module.
    sbom = next((m["SBOM"] for m in msgs if isinstance(m, dict) and "SBOM" in m), None)
    if not sbom or not any(mod.get("path") == "stdlib" for mod in sbom.get("modules") or []):
        raise InputError(f"{path}: govulncheck output has no SBOM with the stdlib module (incomplete scan)")
    osv = {m["osv"]["id"]: m["osv"] for m in msgs if isinstance(m, dict) and "osv" in m}
    rows, seen = [], set()
    for m in msgs:
        f = m.get("finding") if isinstance(m, dict) else None
        if isinstance(m, dict) and "finding" in m and not isinstance(f, dict):
            raise InputError(f"{path}: a govulncheck finding message is not an object")
        # Present means typed (govulncheck omits an empty field, it never writes null), and
        # `in`, not `or`: an empty object of the wrong type is falsy and would pass.
        if f is not None and (not isinstance(f, dict) or not isinstance(f.get("osv"), str) or not f["osv"]
                              or ("fixed_version" in f and not isinstance(f["fixed_version"], str))
                              or ("trace" in f and not isinstance(f["trace"], list))
                              or not all(isinstance(t, dict) and isinstance(t.get("module", ""), str)
                                         and isinstance(t.get("version", ""), str)
                                         for t in f.get("trace") or [])):
            raise InputError(f"{path}: a govulncheck finding is not shaped as one")
        if not f or not f.get("fixed_version"):
            continue
        trace = f.get("trace") or [{}]
        mod = trace[0].get("module", "?")
        ver = trace[0].get("version", "?")
        key = (f["osv"], mod)
        if key in seen:
            continue
        seen.add(key)
        aliases = osv.get(f["osv"], {}).get("aliases") or []
        if not isinstance(aliases, list) or not all(isinstance(a, str) for a in aliases):
            raise InputError(f"{path}: aliases of {f['osv']} is not a list of strings")
        if gate:
            rows.append((f["osv"], "-", mod, ver, f["fixed_version"], "bump", "", tuple(sorted(set(aliases)))))
            continue
        cve = next((a for a in aliases if a.startswith("CVE-")), "")
        vid = f"{f['osv']} ({cve})" if cve else f["osv"]
        # stdlib is fixed by raising the pinned GO_VERSION; any other module by go.mod.
        rows.append((vid, "-", mod, ver, f["fixed_version"],
                     "bump", ""))
    return rows


def cell(s):
    """Scanner text lands in a Markdown table on a public issue: no pipes, no newlines."""
    s = str(s).replace("|", "/").replace("\n", " ").replace("\r", " ").strip()
    return s if len(s) <= MAX_CELL else s[:MAX_CELL - 1] + "…"


def key_cell(s):
    """An accept-list key shown in the gate summary, as a code span so Markdown does not
    rewrite it (`*`, `&amp;`, `\\`); a `|` is escaped for the table. This is for reading: the exact
    key to copy is in the --keys file, which no renderer touches."""
    s = str(s).replace("\t", " ").replace("\n", " ").replace("\r", " ").replace("|", "\\|")
    fence = "`" * (max((len(m) for m in re.findall("`+", s)), default=0) + 1)
    pad = " " if s.startswith("`") or s.endswith("`") else ""
    return f"{fence}{pad}{s}{pad}{fence}"


def keys_tsv(verdicts):
    """Accept-list rows to paste, one per new finding (an expired one already has its row): the
    key exactly as the gate matches it, then placeholders that the list's own check refuses
    until a person fills them in. A key holding a tab or newline cannot be a TSV cell, so that
    finding can only be fixed. A finding in two targets is one row, as the list wants it."""
    out = ["# Rows for deploy/release/vuln-accepted.tsv, one per new finding. Replace the reason,",
           "# the issue and the review_by date before committing; the list refuses them as they are."]
    seen = set()
    for verdict, _, target, r in verdicts:
        key = (r[0], r[2], r[6])
        if verdict != "new" or key in seen:
            continue
        seen.add(key)
        if any(c in k for k in key for c in "\t\n\r"):
            out.append(f"# {verdict} in {target}: a tab or newline in its key, so it cannot be listed; fix it")
            continue
        out.append("\t".join(key + ("REASON", "#ISSUE", "YYYY-MM-DD")))
    return "\n".join(out) + "\n"


def fixed_cell(s):
    parts = [p.strip() for p in str(s).split(",")]
    if len(parts) > MAX_FIXED_VERSIONS:
        parts = parts[:MAX_FIXED_VERSIONS] + ["…"]
    return ", ".join(parts)


def render(release, targets):
    total = sum(len(rows) for _, _, rows in targets)
    rebuild = sum(1 for _, _, rows in targets for r in rows if r[5] == "rebuild")
    out = [MARKER, "",
           f"The latest published release is **{release}**. Its images and native rootfs "
           f"contain **{total}** fixable finding(s) "
           "(HIGH/CRITICAL with a fixed version; Go findings from `govulncheck`, which has no severity).", ""]
    if total:
        out += [f"- **{rebuild}** can be cured by rebuilding with current Debian archive fixes or a refreshed base image "
                "(remedy `rebuild`): cut a patch release.",
                f"- **{total - rebuild}** need a pin or dependency bump (remedy `bump`: a Go module or the pinned Go "
                "standard library, an npm package, a baked tool): fix those through a normal PR first; a rebuild alone does not move them.",
                f"- How to cut the patch release: [{DOC_URL.rsplit('/', 1)[1]}]({DOC_URL}).", ""]
    for label, arches, rows in targets:
        out.append(f"### {label} ({', '.join(arches)})" if arches else f"### {label}")
        out.append("")
        if not rows:
            out += ["No fixable HIGH/CRITICAL findings.", ""]
            continue
        order = {"CRITICAL": 0, "HIGH": 1}
        rows = sorted(rows, key=lambda r: (order.get(r[1], 2), r[0], r[2]))
        out += ["| ID | Severity | Package | Installed | Fixed in | Remedy | Where | Arch |",
                "|---|---|---|---|---|---|---|---|"]
        shown = 0
        for r in rows[:MAX_ROWS_PER_TARGET]:
            line = "| " + " | ".join(cell(c) for c in r[:4] + (fixed_cell(r[4]),) + r[5:]) + " |"
            if sum(len(x) + 1 for x in out) + len(line) > BODY_BUDGET:
                break
            out.append(line)
            shown += 1
        if len(rows) > shown:
            out.append("")
            out.append(f"…and {len(rows) - shown} more (see the workflow run's artifact).")
        out.append("")
    out += ["---",
            "Opened and updated by `image-vuln-scan.yml`. It closes when a scan of the latest "
            "published release finds nothing fixable. Published tags are immutable: the fix "
            "ships as a new patch version, never a re-pushed tag.", ""]
    return "\n".join(out), total


def merge_arches(parsed):
    """[(label[@arch], rows)] -> [(label, [arch...], rows)], one entry per label in first-seen order.

    The same target is scanned once per architecture. A finding that appears on several
    is ONE row (counted once) whose last column names them; a finding of one architecture
    names just that one. A label without `@arch` is its own target with no architecture.
    """
    order, arches, rows = [], {}, {}
    for label, r in parsed:
        base, sep, arch = label.rpartition("@")
        if not sep or not base:
            base, arch = label, ""
        if base not in rows:
            order.append(base)
            arches[base], rows[base] = [], {}
        if arch and arch not in arches[base]:
            arches[base].append(arch)
        for row in r:
            rows[base].setdefault(row, []).append(arch)
    return [(b, arches[b], [row + (", ".join(a for a in arches[b] if a in seen) or "-",)
                            for row, seen in rows[b].items()]) for b in order]


def load_accept(path):
    """The accept list: {(id, package, where): (reason, issue, review_by date)}.

    Tab-separated, `#` comment lines and blank lines allowed, then the header row, then one row
    per accepted finding. Anything else (a missing header, a short row, an empty cell, an issue
    that is not `#N`, a date that is not YYYY-MM-DD, a repeated key) is an error, never an empty
    list: a list the gate cannot read must not let every finding through or block on noise.
    """
    try:
        with open(path, encoding="utf-8") as f:
            lines = f.read().split("\n")
    except (OSError, UnicodeDecodeError) as e:
        raise InputError(f"{path}: {getattr(e, 'strerror', None) or e}")
    rows, header = {}, False
    for n, raw in enumerate(lines, 1):
        line = raw.rstrip("\r")
        if not line.strip() or line.startswith("#"):
            continue
        cells = line.split("\t")
        if not header:
            if tuple(cells) != ACCEPT_HEADER:
                raise InputError(f"{path}:{n}: want the header {'<TAB>'.join(ACCEPT_HEADER)}")
            header = True
            continue
        if len(cells) != len(ACCEPT_HEADER) or any(not c.strip() or c != c.strip() for c in cells):
            raise InputError(f"{path}:{n}: want {len(ACCEPT_HEADER)} non-empty tab-separated cells")
        vid, pkg, where, reason, issue, review_by = cells
        if reason == "REASON":
            raise InputError(f"{path}:{n}: the reason is still the accept-rows.tsv placeholder")
        if not re.fullmatch(r"#[0-9]+", issue):
            raise InputError(f"{path}:{n}: issue {issue!r} is not #N")
        try:
            if not re.fullmatch(r"[0-9]{4}-[0-9]{2}-[0-9]{2}", review_by):
                raise ValueError
            due = datetime.date.fromisoformat(review_by)
        except ValueError:
            raise InputError(f"{path}:{n}: review_by {review_by!r} is not a YYYY-MM-DD date")
        key = (vid, pkg, where)
        if key in rows:
            raise InputError(f"{path}:{n}: {vid} / {pkg} / {where} is listed twice")
        rows[key] = (reason, issue, due)
    if not header:
        raise InputError(f"{path}: no header row")
    return rows


def judge(parsed, accept, today):
    """[(kind, label, gate rows)] -> (verdict rows, accept keys that matched nothing).

    A verdict row is (verdict, note, target, row) with verdict `new`, `expired`, `accepted` or
    `rebuild`; the first two block. The same finding in two targets is two rows: each target is
    a separate thing that ships. A govulncheck row's `where` becomes its binary's label
    (release-gate passes af-cp / workspace-agent). Two list rows that match one finding (its
    GO- id and a CVE alias, say) are an error: which review date applies would be a guess.
    """
    out, used = [], set()
    for kind, label, rows in parsed:
        target = label.rpartition("@")[0] or label
        for row in rows:
            if kind == "govulncheck":
                row = row[:6] + (target,) + row[7:]
            keys = [k for k in ((i, row[2], row[6]) for i in (row[0],) + row[7]) if k in accept]
            if len(keys) > 1:
                raise InputError(f"accept list: {len(keys)} rows match {row[0]} / {row[2]} / {row[6]} "
                                 f"({', '.join(k[0] for k in keys)}); keep one")
            if keys:
                used.update(keys)
                reason, issue, due = accept[keys[0]]
                if today > due:
                    out.append(("expired", f"review-by {due.isoformat()} passed ({issue})", target, row))
                else:
                    out.append(("accepted", f"{issue} until {due.isoformat()}: {reason}", target, row))
            elif row[5] == "rebuild":
                out.append(("rebuild", "unpinned Debian package: a later build picks up the fix", target, row))
            else:
                out.append(("new", "not on the accept list", target, row))
    return out, sorted(k for k in accept if k not in used)


BLOCKING = ("new", "expired")


def render_gate(verdicts, unused, accept_path, keys_name=None):
    blocking = [v for v in verdicts if v[0] in BLOCKING]
    out = [f"**{len(verdicts)}** fixable finding(s) (HIGH/CRITICAL with a fixed version; Go findings "
           f"from `govulncheck`), **{len(blocking)}** blocking.", ""]
    if blocking:
        out += [f"A blocking finding is fixed by a pin or dependency bump, or accepted by a one-line PR to "
                f"`{accept_path}` with a reason, a tracking issue and a review-by date "
                f"([{DOC_URL.rsplit('/', 1)[1]}]({DOC_URL}))."
                + (f" Copy the key from `{keys_name}` in the run's artifact, not from this page: "
                   "it holds each new finding as a list row, exactly as the gate matches it." if keys_name else ""), ""]
    order = {"new": 0, "expired": 1, "rebuild": 2, "accepted": 3}
    sev = {"CRITICAL": 0, "HIGH": 1}
    for title, kinds in (("Blocking", BLOCKING), ("Not blocking", ("rebuild", "accepted"))):
        rows = sorted((v for v in verdicts if v[0] in kinds),
                      key=lambda v: (order[v[0]], v[2], sev.get(v[3][1], 2), v[3][0], v[3][2], v[3][6]))
        out += [f"### {title} ({len(rows)})", ""]
        if not rows:
            out += ["None.", ""]
            continue
        # ID, Package and Where are the accept list's key, shown as code for reading; the exact
        # key to copy is in the --keys file.
        out += ["| Verdict | ID | Package | Where | Severity | Installed | Fixed in | Remedy | Aliases | Target | Note |",
                "|---|---|---|---|---|---|---|---|---|---|---|"]
        for verdict, note, target, r in rows:
            # The key cells are never shortened, and a `|` is escaped rather than replaced, so
            # the rendered summary shows the key exactly as the list has to name it.
            key = tuple(key_cell(c) for c in (r[0], r[2], r[6]))
            rest = (r[1], r[3], fixed_cell(r[4]), r[5], ", ".join(r[7]) or "-", target, note)
            out.append("| " + " | ".join((cell(verdict),) + key + tuple(cell(c) for c in rest)) + " |")
        out.append("")
    if unused:
        out += [f"### Accept-list rows that matched nothing ({len(unused)})", "",
                "Remove them once the finding is gone from every target (the post-publish scan "
                "covers the native rootfs and arm64, which this gate does not).", "",
                "| ID | Package | Where |", "|---|---|---|"]
        out += ["| " + " | ".join(key_cell(c) for c in k) + " |" for k in unused]
        out.append("")
    return "\n".join(out), len(blocking)


def main(argv):
    ap = argparse.ArgumentParser()
    ap.add_argument("--release", help="the issue body's release (report mode)")
    ap.add_argument("--accept", metavar="TSV", help="gate mode: judge against this accept list")
    ap.add_argument("--today", help="gate mode: YYYY-MM-DD for the review-by check (default: today, UTC)")
    ap.add_argument("--out", required=True)
    ap.add_argument("--keys", metavar="TSV", help="gate mode: write accept-list rows for the blocking findings here")
    ap.add_argument("--pinned-dockerfile", help="Dockerfile whose pkg=${ARG} pins are never `rebuild`")
    ap.add_argument("--trivy", action="append", default=[], metavar="LABEL=FILE")
    ap.add_argument("--govulncheck", action="append", default=[], metavar="LABEL=FILE")
    a = ap.parse_args(argv)
    if bool(a.release) == bool(a.accept):
        print("give exactly one of --release (issue body) and --accept (gate)", file=sys.stderr)
        return 2
    specs = [(p, "trivy") for p in a.trivy] + [(p, "govulncheck") for p in a.govulncheck]
    if not specs:
        print("no inputs", file=sys.stderr)
        return 2
    parsed = []
    try:
        pinned = pinned_packages(a.pinned_dockerfile) if a.pinned_dockerfile else frozenset()
        for spec, kind in specs:
            label, sep, path = spec.rpartition("=")
            if not sep or not label:
                raise InputError(f"bad spec {spec!r}, want LABEL=FILE")
            gate = bool(a.accept)
            parsed.append((kind, label, parse_trivy(path, pinned, gate) if kind == "trivy"
                           else parse_govulncheck(path, gate)))
        if a.accept:
            accept = load_accept(a.accept)
            try:
                if a.today is None:
                    today = datetime.datetime.now(datetime.timezone.utc).date()
                elif re.fullmatch(r"[0-9]{4}-[0-9]{2}-[0-9]{2}", a.today):
                    today = datetime.date.fromisoformat(a.today)
                else:
                    raise ValueError
            except ValueError:
                raise InputError(f"--today {a.today!r} is not a YYYY-MM-DD date")
        if a.accept:
            verdicts, unused = judge(parsed, accept, today)
    except InputError as e:
        print(f"ERROR: {e}", file=sys.stderr)
        return 2
    except (AttributeError, KeyError, TypeError, ValueError) as e:
        # Input of an unexpected shape: exit 2 like any unreadable input, never 1 (which the
        # gate reads as "findings") or a traceback's 1.
        print(f"ERROR: unexpected scanner or list content: {e!r}", file=sys.stderr)
        return 2
    if a.accept:
        body, blocking = render_gate(verdicts, unused, a.accept,
                                     a.keys.rsplit("/", 1)[-1] if a.keys else None)
        if a.keys:
            with open(a.keys, "w", encoding="utf-8") as f:
                f.write(keys_tsv(verdicts))
        with open(a.out, "w", encoding="utf-8") as f:
            f.write(body)
        print(f"fixable={len(verdicts)}")
        print(f"blocking={blocking}")
        return 1 if blocking else 0
    body, total = render(a.release, merge_arches([(label, rows) for _, label, rows in parsed]))
    with open(a.out, "w", encoding="utf-8") as f:
        f.write(body)
    print(f"fixable={total}")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
