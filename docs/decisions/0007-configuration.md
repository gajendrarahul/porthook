# 0007: Configuration format and sources

Status: accepted (implemented in Milestone 1)

## Context

YAML is required. `gopkg.in/yaml.v3` has had no release since May 2022. The YAML organisation now publishes `go.yaml.in/yaml/v3` (v3.0.6, October 2026) and `v4` (v4.0.0, November 2026).

## Decision

Use `go.yaml.in/yaml/v3` with unknown keys rejected. Merge flags, environment, file and defaults in our own small package, without Viper. Read only the user's config file or one named explicitly.

## Consequences

- We avoid a first major release that is weeks old. Moving to v4 later touches one package.
- Typos fail loudly.
- There is no per-project configuration until a trust model is designed.
