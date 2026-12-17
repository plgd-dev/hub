# Security Policy

## Supported Versions

The plgd hub v2 release line is currently supported.

| Version                        | Supported |
|--------------------------------|-----------|
| Latest v2.x release            | Yes       |
| Older v2.x releases, v1.x      | No        |

Security fixes are developed against the `main` branch and released in the next v2 release, together with its Docker images and Helm chart.

Backporting security fixes to older releases is not guaranteed. Users should upgrade to the latest available v2 release to receive security updates.

This policy will be updated if the project's supported release lines change.

## Reporting a Vulnerability

The plgd hub maintainers take security vulnerabilities seriously.

**Please do not report security vulnerabilities through public GitHub issues.**

If you discover a potential security vulnerability in plgd hub, please report it privately using one of the following methods:

- **GitHub Security Advisories:** https://github.com/plgd-dev/hub/security/advisories/new
- **Email:** security@plgd.dev

Please include as much information as possible to help us understand and reproduce the issue.

A report should ideally contain:

- A description of the vulnerability.
- Affected plgd hub versions, services and deployment method (Helm chart, bundle image, Docker images).
- Relevant configuration (for example the OAuth2 provider, the event store, enabled APIs).
- Potential security impact.
- Steps to reproduce the issue.
- A proof of concept or minimal reproducer, if available.
- Any suggested mitigation or fix.

Please allow the maintainers reasonable time to investigate and address the issue before making it public.

## Scope

The following types of security issues are particularly relevant to plgd hub:

- Remote code execution.
- Tenant isolation bypasses: reading, changing or observing devices, resources, events or other data of another owner.
- Authentication or authorization bypasses in the gRPC, HTTP, WebSocket, cloud-to-cloud or CoAP APIs, including JWT and OAuth2 token validation.
- Device identity issues: a device acting as another device, or publishing or updating resources it does not own.
- Certificate authority and device provisioning service issues: signing certificates for identities the requester is not entitled to.
- Server-side request forgery through cloud-to-cloud callbacks or other configurable endpoints.
- Denial of service, memory exhaustion or uncontrolled resource allocation caused by devices or clients.
- TLS, DTLS and mTLS configuration or implementation issues.
- Information disclosure between tenants, clients or sessions.
- Injection into the event store queries, snippet conditions or other expressions.

Reports should demonstrate a realistic security impact and an applicable attack scenario.

Issues that need control of the hub's configuration or infrastructure (for example the database, NATS or the OAuth2 provider), the test OAuth2 server and test certificates in this repository, and issues entirely within the responsibility of a deployment are generally outside the security vulnerability scope.

## Response and Disclosure Process

The plgd hub maintainers aim to handle security reports promptly and transparently.

We follow these response targets:

- **Acknowledgement:** We aim to acknowledge receipt of a vulnerability report within 5 business days.
- **Initial assessment:** We aim to provide an initial assessment within 10 business days.
- **Status updates:** We aim to keep the reporter informed about investigation progress and remediation plans.
- **Target disclosure timeline:** We aim to resolve and disclose reported vulnerabilities within 90 calendar days of the initial report.

These are target timelines rather than guaranteed deadlines. Complex vulnerabilities may require additional investigation or coordination.

## Coordinated Disclosure and Disclosure Deadlines

We request that reporters keep vulnerability details confidential while a fix or mitigation is being developed.

The reporter and maintainers should coordinate a reasonable disclosure date, taking into account the vulnerability severity, affected users and availability of a fix.

The default disclosure target is 90 calendar days from the initial report.

If the maintainers do not acknowledge the report, fail to provide meaningful updates, or are unable to develop a fix or mitigation within a reasonable timeframe, the reporter may proceed with coordinated public disclosure after the 90-day period.

If additional time is necessary, the maintainers should communicate the reason and propose a revised disclosure date. Any extension should be agreed upon with the reporter.

For actively exploited vulnerabilities or situations presenting an immediate risk to users, an earlier disclosure timeline may be appropriate.

If the maintainers become unresponsive, the reporter is encouraged to make reasonable attempts to contact them through the alternative reporting channel listed above before proceeding with public disclosure.

The maintainers will make reasonable efforts to coordinate disclosure, publish a security advisory and provide a patched release when appropriate.

Reporters will be credited in security advisories when requested and appropriate.

## Security Advisories

Published security advisories and vulnerability information are available at:

https://github.com/plgd-dev/hub/security/advisories

## Dependencies

Security issues affecting third-party dependencies should generally be reported to the respective upstream maintainers.

However, if a vulnerability in a dependency creates a demonstrable security issue in plgd hub through its integration or usage, please report it to the plgd hub maintainers as described above.
