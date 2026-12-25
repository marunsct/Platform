# SPDX-License-Identifier: Apache-2.0
"""deploy/test.sh: a run of keycloak/update_realm.py that stops anywhere while it replaces the operators' condition is
finished by the next one, and operators are asked for a second factor at every moment between.

    python3 -I deploy/test_realm_swap.py <keycloak/update_realm.py>

It has a stand-in for the few calls of Keycloak's admin API that this step makes (deploy/test_realm_update.py does the
same against Keycloak itself), and stops the run before each request that changes something, and just after it.
"""
import copy
import importlib.util
import itertools
import sys
import urllib.parse

sys.dont_write_bytecode = True
spec = importlib.util.spec_from_file_location("update_realm", sys.argv[1])
u = importlib.util.module_from_spec(spec)
spec.loader.exec_module(u)
ROLE = "matura-operator"


class Stopped(Exception):
    pass


class Keycloak:
    """The sub-flow's own steps in order, and every setting by id. Two settings cannot have one alias."""

    def __init__(self):
        self.ids = (f"id{n}" for n in itertools.count())
        self.configs = {"c": {"id": "c", "alias": u.OPERATOR_CONFIG, "config": {"condUserRole": ROLE}}}
        self.steps = [self.step(u.STOCK_CONDITION, "REQUIRED", "c"), self.step("conditional-flow", "CONDITIONAL"),
                      self.step("matura-second-factor", "REQUIRED")]
        self.left, self.after, self.writes = None, False, 0

    def step(self, provider, requirement, config=None):
        out = {"id": next(self.ids), "providerId": provider, "requirement": requirement, "level": 0}
        return {**out, "authenticationConfig": config} if config else out

    def executions(self, flow):
        assert flow == u.OPERATOR_SUBFLOW, flow
        return copy.deepcopy(self.steps)

    def call(self, method, path, body=None, missing_ok=False):
        if method == "GET":
            return self.answer(method, path, body)
        self.writes += 1
        if self.left == 0 and not self.after:
            raise Stopped
        out = self.answer(method, path, body)
        self.asked()
        if self.left == 0:
            raise Stopped
        if self.left is not None:
            self.left -= 1
        return out

    def answer(self, method, path, body):
        parts = [urllib.parse.unquote(p) for p in path.split("/")[2:]]
        found = next((s for s in self.steps if s["id"] in parts), None)
        if parts[0] == "flows" and method == "GET":
            return self.executions(parts[1])
        if parts[0] == "flows" and method == "PUT":
            next(s for s in self.steps if s["id"] == body["id"])["requirement"] = body["requirement"]
        elif parts[0] == "flows" and method == "POST" and parts[-1] == "execution":
            self.steps.append(self.step(body["provider"], "DISABLED"))
        elif parts[0] == "executions" and method == "POST" and parts[-1] == "config":
            assert body["alias"] not in [c["alias"] for c in self.configs.values()], "409: that alias exists"
            new = next(self.ids)
            self.configs[new] = {**copy.deepcopy(body), "id": new}
            found["authenticationConfig"] = new
        elif parts[0] == "executions" and method == "POST" and parts[-1] == "raise-priority":
            at = self.steps.index(found)
            if at:
                self.steps[at - 1:at + 1] = [found, self.steps[at - 1]]
        elif parts[0] == "executions" and method == "DELETE":
            self.steps.remove(found)
            self.configs.pop(found.get("authenticationConfig"), None)
        elif parts[0] == "config" and method == "GET":
            return copy.deepcopy(self.configs[parts[1]])
        elif parts[0] == "config" and method == "PUT":
            self.configs[parts[1]] = copy.deepcopy(body)
        else:
            raise AssertionError(f"{method} {path}: not in the stand-in")

    def asked(self):
        """Every condition that is on names the operator role, and there is one."""
        on = [s for s in self.steps if s["providerId"] in (u.STOCK_CONDITION, u.OPERATOR_CONDITION)
              and s["requirement"] == "REQUIRED"]
        roles = [self.configs.get(s.get("authenticationConfig"), {}).get("config", {}).get("condUserRole") for s in on]
        assert roles and set(roles) == {ROLE}, f"operators are not asked: {self.steps}"

    def shape(self):
        return [(s["providerId"], s["requirement"], (self.configs.get(s.get("authenticationConfig")) or {}).get("alias"))
                for s in self.steps], sorted(c["alias"] for c in self.configs.values())


def update(kc):
    state, found = u.operator_condition(kc, ROLE)
    if state != "current":
        u.swap_operator_condition(kc, found, ROLE)
    return state


whole = Keycloak()
assert update(whole) == "stock" and u.operator_condition(whole, ROLE)[0] == "current"
want, writes = whole.shape(), whole.writes
assert want == ([(u.OPERATOR_CONDITION, "REQUIRED", u.OPERATOR_CONFIG), ("conditional-flow", "CONDITIONAL", None),
                 ("matura-second-factor", "REQUIRED", None)], [u.OPERATOR_CONFIG]), want
failed = 0
every = range(writes)
for after, stops in itertools.product((False, True), [[n] for n in every] + [[n, m] for n in every for m in every]):
    kc = Keycloak()
    try:
        for kc.left in stops:
            kc.after = after
            try:
                update(kc)
            except Stopped:
                pass
        kc.left = None
        update(kc)
        assert kc.shape() == want, kc.shape()
        assert update(kc) == "current"
    except Exception as err:  # noqa: BLE001 - each is a failure of this case
        failed += 1
        print(f"FAIL  stopped {'after' if after else 'before'} change {[n + 1 for n in stops]} of {writes}: {err!r}")
# what the script's earlier version left when it was tried again: a second condition, off and without settings
kc = Keycloak()
kc.left, kc.after = 2, True
try:
    update(kc)
except Stopped:
    kc.left = None
kc.steps.append(kc.step(u.OPERATOR_CONDITION, "DISABLED"))
update(kc)
if kc.shape() != want:
    failed += 1
    print(f"FAIL  a second condition: {kc.shape()}")
print(f"{writes} changes, {failed} failures")
sys.exit(1 if failed else 0)
