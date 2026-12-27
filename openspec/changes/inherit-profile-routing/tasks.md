## 1. Profile contract
- [x] 1.1 Add editable optional typed profile policy, validation and tests including inactive profiles and backward compatibility.
- [x] 1.2 Resolve inherited automatic services, eligible unknown destinations and explicit exceptions without broadening capture.

## 2. Runtime
- [x] 2.1 Implement bounded, synchronized per-destination failure, exhaustion and recovery decisions for new flows.
- [x] 2.2 Enforce safety and automation gates on primary, retries, probes, quality selection and alternate exits.
- [x] 2.3 Expose the effective policy and decision reason in diagnostics consistent with actual flow planning.

## 3. Verification
- [x] 3.1 Cover negative cases, profile switching, evidence isolation, fixed VPN, manual mode and live flow preservation.
- [x] 3.2 Document first setup, profile edits, exceptions, support limits and relevant contracts in Russian.
- [x] 3.3 Run applicable CONTRIBUTING checks and strict OpenSpec validation. Report exact failures and skipped checks.

## 4. Capabilities
- [x] 4.1 Integrate ordered direct, Zapret, VPN, alternate authorized VPN node and service-specific TGWS choices through capability-aware adapters. Test real selection and unsupported/unavailable reasons.
- [x] 4.2 Demonstrate editable default, TGWS exception, VPN-only with alternate exit, no-VPN and local-only profiles. Check stronger restrictions across these cases.
