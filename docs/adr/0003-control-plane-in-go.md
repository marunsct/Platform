# 0003 — Control plane in Go

Status: accepted · 2026-10-11. Built as `maturad`, `matura` and `matura-conformance` in Go. Superseded in part by
[plan 16](../plan/16-product-definition.md): no operator, no separate workers, no Cluster API, NATS or React UI kit;
OpenBao is one of the key services an installation may use.

## Context
The control plane drives Kubernetes (operator, Cluster API), Keycloak, OpenFGA, OpenBao and NATS, and must be easy for
others to run.

## Decision
Write `maturad`, workers, operator and CLI in Go. Keycloak extensions in Java. Consoles in React/TypeScript.
SDKs in Python, TypeScript, Go (and React UI kit).

## Alternatives
Python (FastAPI) like AgentCanvas: faster for the current team, weaker for operators and single-binary distribution.
TypeScript/Node: one language with the consoles, weaker Kubernetes ecosystem.

## Consequences
+ Native fit with Kubernetes tooling, small static binaries, good performance.
− A second backend language in the suite; mitigated by a language-neutral API and first-class Python SDK.
