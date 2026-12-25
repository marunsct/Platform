#!/usr/bin/env python3
# SPDX-License-Identifier: Apache-2.0
"""Gives the realm the mail server of the settings, which Keycloak's realm import does only the first time.

    KC_ADMIN_USER=admin KC_ADMIN_PASSWORD=... MATURA_KEYCLOAK_SMTP_HOST=... python3 realm_mail.py --url http://keycloak:6002

It reads the MATURA_KEYCLOAK_SMTP_* that the import reads. Without MATURA_KEYCLOAK_SMTP_HOST it changes nothing: the
realm keeps the mail server it has. It never prints the password.
"""
import argparse
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from require_operator_second_factor import Keycloak, admin_token  # noqa: E402

FIELDS = {"host": "HOST", "port": "PORT", "from": "FROM", "starttls": "STARTTLS", "ssl": "SSL", "auth": "AUTH",
          "user": "USER", "password": "PASSWORD"}


def wanted():
    """The realm's smtpServer as the settings give it; None without a mail server."""
    values = {field: os.environ.get("MATURA_KEYCLOAK_SMTP_" + name, "") for field, name in FIELDS.items()}
    return {field: value for field, value in values.items() if value} if values["host"] else None


def main():
    p = argparse.ArgumentParser(description="Give the realm the mail server of the settings.")
    p.add_argument("--url", required=True, help="Keycloak's address, without /realms/…")
    p.add_argument("--realm", default="matura")
    args = p.parse_args()
    smtp = wanted()
    if smtp is None:
        print("No mail server is set: the realm's mail settings stay as they are.")
        return 0
    # always written: Keycloak never shows the password it has, so there is no telling whether it is this one
    Keycloak(args.url, args.realm, admin_token(args.url)).call("PUT", "", {"realm": args.realm, "smtpServer": smtp})
    print(f"The realm sends mail through {smtp['host']}.")
    return 0


if __name__ == "__main__":
    sys.exit(main())
