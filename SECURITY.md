# Security policy

## Reporting a vulnerability

Please report vulnerabilities privately. Do not open public issues, pull requests or discussions about them.

1. **GitHub private vulnerability reporting** (preferred): open the repository's **Security** tab and choose
   **Report a vulnerability**. This creates a private advisory that only you and the maintainers can see.
2. **Email**: `[TO BE FILLED IN BY THE PROJECT OWNER: security contact address]`. Until an address is published here,
   use GitHub.

If the **Report a vulnerability** button is not there, ask the maintainers for a private channel in an issue that says
nothing about the vulnerability.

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
| 1.0 (not released yet) | will be supported from its release |
| builds from before 1.0 | no; move to the newest code |

`[TO BE CONFIRMED BY THE PROJECT OWNER: how long each release line gets security fixes after 1.0. Until this is
decided, only the newest release is supported.]`

## Scope

In scope: `maturad` and its APIs, the portal, the Keycloak extension, the Python, TypeScript and Go SDKs, the Helm
chart, the container images built from this repository and the scripts in it. The Compose stack is for development and
has public passwords by design. Report vulnerabilities in Keycloak, OpenFGA or PostgreSQL to those projects; tell us
too if Matura's configuration makes one worse.
