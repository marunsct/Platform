# SPDX-License-Identifier: Apache-2.0
"""deploy/test.sh: what keycloak/update_realm.py --languages makes of a realm's settings, without a Keycloak
(deploy/test_realm_update.py does it with one).

    python3 -I deploy/test_realm_languages.py <keycloak/update_realm.py>
"""
import argparse
import importlib.util
import sys

sys.dont_write_bytecode = True
spec = importlib.util.spec_from_file_location("update_realm", sys.argv[1])
u = importlib.util.module_from_spec(spec)
spec.loader.exec_module(u)

for text, want in {"en": [], "": [], " en , ja ": ["en", "ja"], "ja": ["ja"], "ja,en,ja": ["ja", "en"]}.items():
    assert u.languages(text) == want, (text, u.languages(text))
for text in ("fr", "en,de", "ja-JP", "en ja"):
    try:
        u.languages(text)
    except argparse.ArgumentTypeError:
        continue
    raise AssertionError(f"{text} was taken")

off = {"internationalizationEnabled": False, "supportedLocales": [], "defaultLocale": ""}
assert u.language_settings(off, []) == {} == u.language_settings({}, [])
made = u.language_settings(off, ["ja", "en"])
assert made == {"internationalizationEnabled": True, "supportedLocales": ["ja", "en"], "defaultLocale": "ja"}, made
assert u.language_settings(made, ["en", "ja"]) == {}, "a second run changes nothing"
own = {"internationalizationEnabled": True, "supportedLocales": ["de", "en"], "defaultLocale": "de"}
assert u.language_settings(own, ["ja", "en"]) == {"internationalizationEnabled": True,
                                                  "supportedLocales": ["de", "en", "ja"]}, "a default set by hand stays"
