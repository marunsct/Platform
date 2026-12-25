# SPDX-License-Identifier: Apache-2.0
"""The kit's own page for a refusal, the same in every SDK (contract §13.2; ``error_page`` in the vectors)."""

from __future__ import annotations

import base64
import hashlib
from html import escape

from .rules import ERRORS

_STYLE = (
    ":root{color-scheme:light dark}"
    "body{margin:0;font:1rem/1.5 system-ui,sans-serif;color:#1b1d21;background:#fff}"
    "main{max-width:30rem;margin:0 auto;padding:15vh 1.25rem 2rem}"
    "h1{margin:0 0 .5rem;font-size:1.5rem;line-height:1.25}"
    "p{margin:0 0 1rem}"
    "ul{margin:0;padding:0;list-style:none}"
    "a{display:inline-block;padding:.625rem 0;color:#0b57d0}"
    "@media(prefers-color-scheme:dark){body{color:#e6e8eb;background:#17181b}a{color:#a8c7fa}}"
)

HEADERS = {
    "Content-Type": "text/html; charset=utf-8",
    "Content-Security-Policy": "default-src 'none'; style-src 'sha256-"
                               f"{base64.b64encode(hashlib.sha256(_STYLE.encode()).digest()).decode()}'; "
                               "base-uri 'none'; form-action 'none'; frame-ancestors 'none'",
    "X-Frame-Options": "DENY",
    "Referrer-Policy": "no-referrer",  # the address of a callback holds a code
}

_SIGN_IN, _CHOOSE = ("/sign-in", "Sign in again"), ("/sign-in?organisation=%40choose", "Choose another organisation")
#: What may help, by code; every page also leads back to the app.
_LINKS = {
    "not_a_member": [_CHOOSE], "app_not_enabled": [_CHOOSE], "tenant_suspended": [_CHOOSE],
    "tenant_pending_deletion": [_CHOOSE], "session_too_large": [_CHOOSE], "access_denied": [_SIGN_IN, _CHOOSE],
    "forbidden": [_CHOOSE, _SIGN_IN],
}


def error_page(code: str, prefix: str, portal_url: str | None) -> str:
    status, text = ERRORS[code]
    heading = "No access" if status == 403 else "Sign-in failed"
    links = [(prefix + path, name) for path, name in _LINKS.get(code, [_SIGN_IN])] + [("/", "Back to the app")]
    if code == "no_organisation" and portal_url:
        links.insert(0, (portal_url, "Open the portal"))
    listed = "".join(f'<li><a href="{escape(to)}">{name}</a></li>\n' for to, name in links)
    return (
        '<!doctype html>\n<html lang="en">\n<head>\n<meta charset="utf-8">\n'
        '<meta name="viewport" content="width=device-width, initial-scale=1">\n'
        f"<title>{heading}</title>\n<style>{_STYLE}</style>\n</head>\n<body>\n<main>\n<h1>{heading}</h1>\n"
        f"<p>{escape(text)}</p>\n<ul>\n{listed}</ul>\n</main>\n</body>\n</html>\n")
