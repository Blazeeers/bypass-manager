## Context

The client owns initial profile creation and edits it through settings.patch. Default is an example profile name, not a reserved ID or mandatory global behavior. Existing profiles, manual mode and capture behavior must remain compatible.

## Goals / Non-Goals

Provide a reusable profile policy with explicit rule exceptions. Do not silently enable data collection, probing, a service, new capture or a provider. No GUI or subscription changes.

## Decisions

- Validate all profiles including inactive ones. Use optional typed settings, strict field checks, bounded thresholds and nonempty distinct ordered choices. Reject unsupported configuration instead of silently mapping it to direct.
- Resolve eligibility first. Apply existing explicit restrictions, capabilities and automation gates before any probe or new flow. Intersect fallback, quality and alternate node decisions with permitted choices. Fixed routes remain stronger. Never infer process identity from host alone.
- Use one deterministic decision procedure in the relay and diagnostics. Scope evidence by network, active policy, destination, transport and port. Bound memory, synchronize concurrent updates and discard old epochs. A failed connection to one target is not a network-wide outage.
- Record reasons for transitions and exhaustion. Check recovery only on authorized evidence or a bounded permitted retry. Keep existing streams pinned.

## Risks / Trade-offs

The adaptive relay currently sees direct/proxy and lacks original process context. Zapret modifies direct traffic. TGWS is application-specific. A probe of a website is not evidence that a UDP session works. Document exact support and fail closed for unsupported combinations. Keep legacy behavior when the optional policy is absent.

## Capability boundary

Separate a pure ordered candidate evaluator from runtime adapters. Cover direct, Zapret, VPN, alternate approved node and Telegram-specific TGWS. Reuse existing service planning and actual node leases. Never toggle a global interceptor per connection, start arbitrary modules or forward arbitrary bytes to an MTProto port. Distinguish readiness from path-specific failure. Where a capability cannot be selected independently, skip with a precise diagnostic and respect exhaustion. Provide a small editable profile example plus focused overrides. Preserve existing client settings if absent. Implement the most complete safe runtime integration possible, explicitly document any physical limits. Include tests that exercise actual routing, not only parsing or a detached planner.
