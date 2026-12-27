## ADDED Requirements

### Requirement: Editable profile defaults
The kernel SHALL accept an optional policy in a routing profile and apply it to eligible automatic rules without duplicating settings per service.

#### Scenario: First configuration
- **WHEN** a client saves a default profile, adds a new auto service and later changes the policy
- **THEN** the service inherits the changed policy on activation without editing its rule or changing another profile

#### Scenario: Unknown destination
- **WHEN** an unmatched captured destination is eligible for automatic selection under existing coverage and permission settings
- **THEN** the active policy applies without expanding capture or overriding an exclusion

### Requirement: Safety and backward compatibility
The kernel SHALL leave existing configurations and manual behavior unchanged and enforce stronger restrictions before applying preferences.

#### Scenario: Fixed VPN
- **WHEN** the default permits direct connections but an explicit VPN-only rule loses its VPN
- **THEN** no direct connection or direct probe is permitted for that destination

#### Scenario: Disabled automation
- **WHEN** a manual or fixed-profile configuration disables automatic path selection
- **THEN** the new policy cannot trigger a path switch

### Requirement: Per-destination failover
The kernel SHALL evaluate failure, exhaustion and recovery for each destination and expose the effective policy and reason for decisions.

#### Scenario: Destination-specific failure
- **WHEN** one destination repeatedly fails on the first permitted path while other sites work
- **THEN** the next allowed path is considered for new connections to that destination only

#### Scenario: Recovery
- **WHEN** return is enabled and recovery criteria are satisfied
- **THEN** new connections prefer the restored path without moving existing flows

#### Scenario: Exhaustion
- **WHEN** all configured paths are unavailable
- **THEN** exhaustion behavior is applied without adding an unlisted route and diagnostics explain the outcome

### Requirement: Capability-aware strategies
Profiles SHALL express ordered strategies independently of installed engines. The implementation SHALL distinguish actual capabilities and reuse existing module and approved node selection mechanisms.

#### Scenario: Optional modules and alternate exits
- **WHEN** a profile requests direct, Zapret, VPN and an alternate authorized VPN exit in order
- **THEN** the planner evaluates distinct available candidates, skips unsupported or forbidden steps with a reason, and never pretends that a direct connection through an active interceptor is a second independent transport

#### Scenario: Application-specific exception
- **WHEN** an explicit Telegram exception requests TGWS then VPN
- **THEN** TGWS is eligible only in its supported client and module context and VPN fallback applies only to captured traffic

#### Scenario: Replaceable client policy
- **WHEN** the default policy is replaced by a VPN-only policy with authorized alternate nodes or a policy without VPN
- **THEN** the same evaluator restricts attempts to those choices without requiring any additional module or widening permissions
