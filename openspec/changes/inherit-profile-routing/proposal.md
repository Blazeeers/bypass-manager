## Why

Issue #9. A client should be able to supply a first editable default profile. Today each service has a path and several independent settings control automation. Repeating an ordered failover strategy per service makes it hard to change consistently.

## What Changes

- Allow an optional policy on any routing profile and explicit exceptions in its rules.
- Evaluate the inherited policy for eligible new connections. Explain path changes and exhaustion.
- Preserve existing configurations, capture scope, manual control, safety and explicitly fixed paths.

## Capabilities

### New Capabilities
- `profile-policy`: optional inherited behavior for new connections in the active profile.

### Modified Capabilities

None.

## Impact

Profile decoding, settings validation, routing decisions, observations, diagnostics, documentation and tests. No automatic creation or activation of a profile, global provider change, or extra capture.
