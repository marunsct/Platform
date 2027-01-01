# Security policy

## Reporting a vulnerability

Please report vulnerabilities privately. Do not open public issues, pull requests or discussions about them.

Use GitHub's private vulnerability reporting: open the repository's **Security** tab and choose **Report a
vulnerability**. Only you and the maintainers can see the report. There is no security email address at present.

If the button is missing, open an issue that asks for a private channel and says nothing about the vulnerability.

Include what you can: the affected component and version or commit, how to reproduce it, what an attacker gains, and
any fix you suggest. Do not test against installations that are not yours, and do not access, change or keep other
people's data.

## What to expect

We aim to acknowledge reports within 3 business days and to release fixes for critical issues within 7 days, with
coordinated disclosure (at most 90 days). Fixes are announced in the [changelog](CHANGELOG.md) and as GitHub security
advisories. We credit reporters who wish to be named.

## Supported versions

| Version | Security fixes |
|---|---|
| Newest release | yes |
| Release candidates | until the next candidate or release; then move to that one |
| Older releases, and builds from source | no; move to the newest release |

## Scope

In scope: `maturad` and its APIs, the portal, the Keycloak extension, the Python, TypeScript and Go SDKs, the Helm
chart, the container images built from this repository and the scripts in it. The set-up for one server
(`scripts/matura-compose`, `deploy/compose/compose.prod.yaml`) is in scope too. The development stack and the quick
start have public passwords by design and are not. Report vulnerabilities in Keycloak, OpenFGA or PostgreSQL to those
projects; tell us too if Matura's configuration makes one worse.
