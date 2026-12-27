#!/usr/bin/env python3
"""AF_SSH on the ECS control-plane task, checked offline against 30-ingress.yaml.

    python3 deploy/local/cfn-ssh-env-test.py

The Ssh parameter is the operator switch of Workspace SSH (ADR 0152). This evaluates the
template's Rules, Conditions and the CP task's Environment and fails when

  - Ssh does not default to off with AllowedValues [off, on], or a default stack emits any SSH
    variable (a stack update that does not name Ssh must change nothing);
  - Ssh=on does not put exactly AF_SSH=1 on the CP (control-plane/internal/sshsrv/signin.go accepts the
    string "1" and nothing else), or Ssh=off still emits it;
  - Ssh=on changes anything else in the CP environment (set difference, and every shared name
    keeps its value);
  - a Rule starts refusing a value of Ssh (the stack's PUBLIC_BASE_URL is always https, so there
    is nothing to refuse; see PARAMETERS.md);
  - SshHelperMin / SshHelperLatest do not default to empty, emit a variable while empty, do not
    deliver a valid semantic version verbatim into AF_SSH_HELPER_MIN / AF_SSH_HELPER_LATEST (each
    into its own variable only), or move any other CP environment entry;
  - the Control Plane's Go sources mention an AF_SSH* variable that no row below covers (a new
    operator setting added to the CP alone, so no template would carry it);
  - their AllowedPattern is missing, differs from the CP's own semantic-version expression
    (control-plane/internal/sshsrv/helper.go sshSemverRE, read from the source here), or lets a malformed
    value through. The CP only logs and ignores such a value, so without the pattern a typo
    would silently become "no minimum" or "nothing announced";
  - an SSH variable that is Workspace-side or CP-derived is wired into the CP environment
    (WORKSPACE_SIDE below).

The next optional SSH variable is one row in SSH_PARAMS (parameter -> variable, empty by default,
semantic version) plus a line in check_go().

Positive controls at the end run the same checks against broken copies of the template.

exit 0 pass, 1 a check failed, 2 the check could not run.
"""
import copy
import importlib.util
import os
import re
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
spec = importlib.util.spec_from_file_location("dek", os.path.join(HERE, "cfn-workspace-dek-test.py"))
dek = importlib.util.module_from_spec(spec)
spec.loader.exec_module(dek)
ROOT = dek.ROOT

# Switch: parameter -> (variable, value the CP accepts when on).
SWITCHES = {"Ssh": ("AF_SSH", "1")}
# Optional semantic-version parameters: parameter -> variable. Empty by default (the variable is
# then absent), verbatim when set, and refused by AllowedPattern when not a semantic version.
SSH_PARAMS = {"SshHelperMin": "AF_SSH_HELPER_MIN", "SshHelperLatest": "AF_SSH_HELPER_LATEST"}
# What the pattern must accept and refuse. Whitespace is refused although the CP trims it: a value
# the pattern lets through must be the value the CP uses.
SEMVER_OK = ("1.2.3", "0.0.0", "10.20.30", "1.4.0-rc.1", "1.4.0-alpha-1", "1.4.0+build.5", "1.4.0-rc.1+b-2")
SEMVER_BAD = ("v1.2.3", "1.2", "1.2.3.4", "01.2.3", "1.02.3", "1.2.3-", "1.2.3-01", "1.2.3+", "1.2.x",
              "latest", "1.2.3 ", " 1.2.3", "1.2.3\n", "1,2,3", ">=1.2.3", "off", "1")
# AF_SSH* names the CP mentions that no template wires. AF_SSH_HELPER_INSTALL_URL is set by an
# operator, but only as a plain CP environment variable: the mirror address the Console's install
# command shows (#6561) is rare, so it has no ECS parameter and no line in the Compose, Kubernetes or
# native templates. Compose's .env and Kubernetes' cp.env reach the CP; the ECS stack and the native
# launcher do not pass it through (guide/operate/run/ssh-helper.md).
NOT_OPERATOR = ("AF_SSH_HELPER_INSTALL_URL",)
# Never operator-set on the CP: the CP sets them on each Workspace runtime, or the Agent defaults them.
WORKSPACE_SIDE = ("AF_WS_SSH", "AF_WS_INCARNATION", "AF_WS_SSHD", "AF_WS_SSH_DIR")


def go_semver():
    """sshSemverRE of the CP without its anchors, read from the source."""
    src = open(os.path.join(ROOT, "control-plane", "internal", "sshsrv", "helper.go")).read()
    m = re.search(r"sshSemverRE = regexp\.MustCompile\((.*?)\)\n", src, re.S)
    if not m:
        raise SystemExit("cfn-ssh-env-test: sshSemverRE not found in control-plane/internal/sshsrv/helper.go")
    lit = "".join(re.findall(r"`([^`]*)`", m.group(1)))
    if not (lit.startswith("^") and lit.endswith("$")):
        raise SystemExit("cfn-ssh-env-test: sshSemverRE is not anchored: %r" % lit)
    return lit[1:-1]


def stack_accepts(tpl, name, val):
    """CloudFormation's parameter validation: the whole value must match AllowedPattern."""
    pat = tpl["Parameters"][name].get("AllowedPattern")
    return pat is None or re.fullmatch(pat, val) is not None


def all_vars():
    return {v for v, _ in SWITCHES.values()} | set(SSH_PARAMS.values())


def check(tpl):
    fails = []
    P = tpl["Parameters"]
    for name in SWITCHES:
        p = P.get(name) or {}
        if p.get("Default") != "off" or p.get("AllowedValues") != ["off", "on"]:
            fails.append("%s must default to 'off' with AllowedValues ['off', 'on']: %r" % (name, p))
    want_pat = "^(%s)?$" % go_semver()
    for name in SSH_PARAMS:
        if (P.get(name) or {}).get("Default") != "":
            fails.append("%s must default to empty" % name)
        if (P.get(name) or {}).get("AllowedPattern") != want_pat:
            fails.append("%s AllowedPattern must be the CP's semantic-version expression or empty: %r, want %r"
                         % (name, (P.get(name) or {}).get("AllowedPattern"), want_pat))
        try:
            for val in ("",) + SEMVER_OK:
                if not stack_accepts(tpl, name, val):
                    fails.append("%s refuses %r, a valid value" % (name, val))
            for val in SEMVER_BAD:
                if stack_accepts(tpl, name, val):
                    fails.append("%s accepts %r, which is not a semantic version" % (name, val))
        except re.error as e:
            fails.append("%s AllowedPattern does not compile: %s" % (name, e))
    base = dek.Ev(tpl, {}).cp_env_names()
    for var in sorted(all_vars() | set(WORKSPACE_SIDE)):
        if var in base:
            fails.append("%s is in the CP environment with every SSH parameter at its default" % var)
    for name, (var, on) in SWITCHES.items():
        for v in ("off", "on"):
            ev = dek.Ev(tpl, {name: v})
            if not ev.rules_ok():
                fails.append("Rules refuse %s=%s; the stack always has an https URL" % (name, v))
            env = ev.cp_env_names()
            got = ev.val(env[var]) if var in env else None
            want = on if v == "on" else None
            if got != want:
                fails.append("%s=%r for %s=%s, want %r" % (var, got, name, v, want))
            for w in WORKSPACE_SIDE:
                if w in env:
                    fails.append("%s reaches the CP environment for %s=%s" % (w, name, v))
            # Nothing else may move: same names, same values, minus the one entry.
            # Raw values: some are intrinsics (!Ref AWS::Region) the evaluator does not resolve.
            rest = {k: x for k, x in env.items() if k != var}
            ref = {k: x for k, x in base.items() if k != var}
            if rest != ref:
                diff = sorted(set(rest) ^ set(ref)) or sorted(k for k in rest if rest[k] != ref.get(k))
                fails.append("%s=%s changes other CP environment entries: %s" % (name, v, diff))
    for name, var in SSH_PARAMS.items():
        for val in ("", "1.2.3", "1.4.0-rc.1+b-2"):
            ev = dek.Ev(tpl, {name: val})
            if not ev.rules_ok():
                fails.append("Rules refuse %s=%r" % (name, val))
            env = ev.cp_env_names()
            got = ev.val(env[var]) if var in env else None
            if got != (val or None):
                fails.append("%s=%r for %s=%r, want %r" % (var, got, name, val, val or None))
            others = {v for n, v in SSH_PARAMS.items() if n != name}
            for o in sorted(others & set(env)):
                fails.append("%s is set when only %s is (%r)" % (o, name, val))
            rest = {k: x for k, x in env.items() if k != var}
            ref = {k: x for k, x in base.items() if k != var}
            if rest != ref:
                fails.append("%s=%r changes other CP environment entries: %s"
                             % (name, val, sorted(set(rest) ^ set(ref)) or "values"))
    return fails


def cp_ssh_vars(extra=""):
    """Every AF_SSH* name the Control Plane's non-test Go sources mention (extra: a source to add)."""
    names = set(re.findall(r"\bAF_SSH[A-Z0-9_]*\b", extra))
    for d, _, files in os.walk(os.path.join(ROOT, "control-plane")):
        for f in files:
            if f.endswith(".go") and not f.endswith("_test.go"):
                names |= set(re.findall(r"\bAF_SSH[A-Z0-9_]*\b", open(os.path.join(d, f)).read()))
    return names


def check_go(extra=""):
    fails = []
    # A variable the CP reads that no row here covers is one the templates forgot.
    known = {v for v, _ in SWITCHES.values()} | set(SSH_PARAMS.values()) | set(NOT_OPERATOR)
    for var in sorted(cp_ssh_vars(extra) - known):
        fails.append("the Control Plane mentions %s, which no template wires: add it to SSH_PARAMS (and to "
                     "30-ingress.yaml and the other templates), or to NOT_OPERATOR if nobody sets it" % var)
    for fname, needle in (("signin.go", 'envx.Or("AF_SSH", "") == "1"'),
                          ("helper.go", 'envx.Or("AF_SSH_HELPER_MIN", "")'),
                          ("helper.go", 'envx.Or("AF_SSH_HELPER_LATEST", "")')):
        path = os.path.join(ROOT, "control-plane", "internal", "sshsrv", fname)
        if needle not in open(path).read():
            fails.append("control-plane/internal/sshsrv/%s no longer contains %s" % (fname, needle))
    return fails


def main():
    tpl = dek.load()
    fails = check(tpl) + check_go()
    if fails:
        for f in fails:
            print("FAIL:", f)
        return 1

    def cp_env(t):
        for c in t["Resources"]["TaskDef"]["Properties"]["ContainerDefinitions"]:
            if c.get("Name") == "cp":
                return c["Environment"]

    def no_wiring(t):
        env = cp_env(t)
        env[:] = [e for e in env if not ("!If" in e and e["!If"][0] == "SshOn")]

    def wrong_value(t):
        for e in cp_env(t):
            if "!If" in e and e["!If"][0] == "SshOn":
                e["!If"][1]["Value"] = "true"

    def also_other(t):
        env = cp_env(t)
        env.append({"!If": ["SshOn", {"Name": "AF_WS_SSH", "Value": "1"}, {"!Ref": "AWS::NoValue"}]})

    def helper_cond(param):
        return "HasSshHelper" + param[len("SshHelper"):]

    def drop_helper(param):
        def f(t):
            env = cp_env(t)
            env[:] = [e for e in env if not ("!If" in e and e["!If"][0] == helper_cond(param))]
        return f

    def swap_helper_vars(t):
        for e in cp_env(t):
            if "!If" in e and e["!If"][0] == "HasSshHelperMin":
                e["!If"][1]["Name"] = "AF_SSH_HELPER_LATEST"

    def helper_always(t):
        t["Conditions"]["HasSshHelperMin"] = {"!Equals": ["a", "a"]}

    def helper_literal(t):
        for e in cp_env(t):
            if "!If" in e and e["!If"][0] == "HasSshHelperLatest":
                e["!If"][1]["Value"] = "9.9.9"

    def helper_pattern(param, new):
        def f(t):
            if new is None:
                t["Parameters"][param].pop("AllowedPattern")
            else:
                t["Parameters"][param]["AllowedPattern"] = new
        return f

    def helper_default(t):
        t["Parameters"]["SshHelperMin"]["Default"] = "1.0.0"

    controls = {
        "wiring removed": no_wiring,
        "SshHelperMin wiring removed": drop_helper("SshHelperMin"),
        "SshHelperLatest wiring removed": drop_helper("SshHelperLatest"),
        "helper variables swapped": swap_helper_vars,
        "helper variable set while empty": helper_always,
        "helper value not passed through": helper_literal,
        "SshHelperMin pattern removed": helper_pattern("SshHelperMin", None),
        "SshHelperLatest pattern removed": helper_pattern("SshHelperLatest", None),
        "SshHelperMin pattern loosened": helper_pattern("SshHelperMin", "^[0-9a-z.+-]*$"),
        "SshHelperLatest pattern drops the empty value": helper_pattern("SshHelperLatest", "^(%s)$" % go_semver()),
        "SshHelperMin default set": helper_default,
        "SshHelperLatest parameter removed": lambda t: t["Parameters"].pop("SshHelperLatest"),
        "condition flipped": lambda t: t["Conditions"].__setitem__("SshOn", {"!Equals": [{"!Ref": "Ssh"}, "off"]}),
        "env always set": lambda t: t["Conditions"].__setitem__("SshOn", {"!Equals": ["a", "a"]}),
        "value the CP rejects": wrong_value,
        "workspace-side variable wired": also_other,
        "default on": lambda t: t["Parameters"]["Ssh"].__setitem__("Default", "on"),
        "allowed values widened": lambda t: t["Parameters"]["Ssh"].__setitem__("AllowedValues", ["off", "on", "1"]),
        "rule that refuses on": lambda t: t.__setitem__("Rules", {"X": {
            "RuleCondition": {"!Equals": [{"!Ref": "Ssh"}, "on"]},
            "Assertions": [{"Assert": {"!Equals": ["a", "b"]}, "AssertDescription": "x"}]}}),
        "parameter removed": lambda t: t["Parameters"].pop("Ssh"),
    }
    # A new operator variable added to the CP alone (no row, no template) must fail.
    if not check_go(extra='x := envx.Or("AF_SSH_HELPER_FOO", "")'):
        fails.append("positive control 'new AF_SSH* variable in the CP only' was not caught")
    controls["new AF_SSH* variable in the CP only"] = None
    for name, m in controls.items():
        if m is None:
            continue
        t = copy.deepcopy(tpl)
        m(t)
        try:
            caught = bool(check(t))
        except KeyError:
            caught = True
        if not caught:
            fails.append("positive control %r was not caught" % name)
    if fails:
        for f in fails:
            print("FAIL:", f)
        return 1
    print("cfn-ssh-env-test: ok (%d positive controls caught)" % len(controls))
    return 0


if __name__ == "__main__":
    sys.exit(main())
