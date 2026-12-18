#!/usr/bin/env python3
"""AF_SSH on the ECS control-plane task, checked offline against 30-ingress.yaml.

    python3 deploy/local/cfn-ssh-env-test.py

The Ssh parameter is the operator switch of Workspace SSH (ADR 0152). This evaluates the
template's Rules, Conditions and the CP task's Environment and fails when

  - Ssh does not default to off with AllowedValues [off, on], or a default stack emits any SSH
    variable (a stack update that does not name Ssh must change nothing);
  - Ssh=on does not put exactly AF_SSH=1 on the CP (control-plane/ssh_signin.go accepts the
    string "1" and nothing else), or Ssh=off still emits it;
  - Ssh=on changes anything else in the CP environment (set difference, and every shared name
    keeps its value);
  - a Rule starts refusing a value of Ssh (the stack's PUBLIC_BASE_URL is always https, so there
    is nothing to refuse; see PARAMETERS.md);
  - an SSH variable that is Workspace-side or CP-derived is wired into the CP environment
    (WORKSPACE_SIDE below).

Adding the helper-version variables of #6562 is an edit to SSH_PARAMS (one row each:
parameter -> variable, optional, empty by default) and nothing else.

Positive controls at the end run the same checks against broken copies of the template.

exit 0 pass, 1 a check failed, 2 the check could not run.
"""
import copy
import importlib.util
import os
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
spec = importlib.util.spec_from_file_location("dek", os.path.join(HERE, "cfn-workspace-dek-test.py"))
dek = importlib.util.module_from_spec(spec)
spec.loader.exec_module(dek)
ROOT = dek.ROOT

# Switch: parameter -> (variable, value the CP accepts when on).
SWITCHES = {"Ssh": ("AF_SSH", "1")}
# Optional free-text parameters: parameter -> variable. Empty by default, verbatim when set.
# #6562 adds SshHelperMin -> AF_SSH_HELPER_MIN and SshHelperLatest -> AF_SSH_HELPER_LATEST here.
SSH_PARAMS = {}
# Never operator-set on the CP: the CP sets them on each Workspace runtime, or the Agent defaults them.
WORKSPACE_SIDE = ("AF_WS_SSH", "AF_WS_INCARNATION", "AF_WS_SSHD", "AF_WS_SSH_DIR")


def all_vars():
    return {v for v, _ in SWITCHES.values()} | set(SSH_PARAMS.values())


def check(tpl):
    fails = []
    P = tpl["Parameters"]
    for name in SWITCHES:
        p = P.get(name) or {}
        if p.get("Default") != "off" or p.get("AllowedValues") != ["off", "on"]:
            fails.append("%s must default to 'off' with AllowedValues ['off', 'on']: %r" % (name, p))
    for name in SSH_PARAMS:
        if (P.get(name) or {}).get("Default") != "":
            fails.append("%s must default to empty" % name)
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
        for val in ("", "1.2.3"):
            ev = dek.Ev(tpl, {name: val})
            env = ev.cp_env_names()
            got = ev.val(env[var]) if var in env else None
            if got != (val or None):
                fails.append("%s=%r for %s=%r, want %r" % (var, got, name, val, val or None))
    return fails


def check_go():
    needle = 'envx.Or("AF_SSH", "") == "1"'
    path = os.path.join(ROOT, "control-plane", "ssh_signin.go")
    if needle not in open(path).read():
        return ["control-plane/ssh_signin.go no longer contains %s" % needle]
    return []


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

    controls = {
        "wiring removed": no_wiring,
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
    for name, m in controls.items():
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
