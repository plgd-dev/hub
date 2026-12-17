# plgd hub Security Threat Model

## 1. Project overview

plgd hub is an open-source, multi-tenant cloud for IoT devices that
implement the Open Connectivity Foundation (OCF) specification. Devices
connect to the hub over CoAP, and users and applications manage them
through gRPC, HTTP and cloud-to-cloud APIs.

The hub is made of these services, each a separate Go binary:

- **coap-gateway**: the device-facing endpoint. Devices connect over
  CoAP over TCP/TLS (and optionally UDP/DTLS), sign up, sign in, publish
  their resources and send resource updates. It uses
  [go-coap](https://github.com/plgd-dev/go-coap).
- **device-provisioning-service (DPS)**: provisions devices over CoAP
  (TLS/DTLS with manufacturer certificates): it issues identity
  certificates, ACLs, cloud configuration and authorization codes.
- **certificate-authority**: a gRPC/HTTP service that signs identity
  certificates for devices and services and keeps signing records.
- **resource-aggregate**: the command side (CQRS/event sourcing). It
  validates commands and stores events in MongoDB or ScyllaDB/Cassandra,
  then publishes them to NATS.
- **resource-directory**: the query side. It projects events into the
  current state of devices and resources and serves them over gRPC.
- **identity-store**: maps devices to their owners.
- **grpc-gateway**: the public gRPC API for users and applications.
- **http-gateway**: the public REST API, WebSocket streaming and the web UI.
- **cloud2cloud-gateway / cloud2cloud-connector**: the OCF cloud-to-cloud
  API, for linking hub with other clouds and their subscriptions and
  webhooks.
- **snippet-service**: applies stored resource configurations to devices
  when conditions (jq expressions) match resource changes.
- **m2m-oauth-server**: issues machine-to-machine OAuth2 tokens.
- **test/oauth-server**: a mock OAuth2 server used only by tests.

Shared code in `pkg/` and `internal/` covers configuration, TLS and
certificate handling, JWT validation, CoAP and gRPC servers, MongoDB
and CQL access, NATS event bus and the event store.

Data flows: device -> coap-gateway -> resource-aggregate -> event store
and NATS -> resource-directory / grpc-gateway / http-gateway /
cloud2cloud-gateway / snippet-service -> clients. Commands from clients
flow back through resource-aggregate to coap-gateway and the device.

## 2. Security objectives

- **Tenant isolation.** A user, device or token of one owner must never
  read, change, observe or delete devices, resources, events, snippets,
  configurations or signing records of another owner.
- **Authentication.** Every public API (gRPC, HTTP, WebSocket,
  cloud-to-cloud, CoAP sign-in) must validate the OAuth2/JWT token
  (signature, issuer, audience, expiry, owner claim) or the device's
  certificate before acting.
- **Device identity.** A device must only act as the device ID bound to
  its certificate and access token; it must not publish, update or
  observe resources of another device.
- **Certificate issuance.** The certificate-authority and DPS must only
  sign certificates for identities the requester is entitled to, with
  the intended key usages and validity.
- **Integrity of the event store.** Commands must not be able to forge,
  reorder or overwrite events of another device or owner.
- **Availability.** Untrusted input from devices or clients must not
  crash a service, exhaust memory, goroutines, connections, database or
  NATS resources, or block other tenants.
- **Confidentiality of secrets.** Private keys, tokens, authorization
  codes and client secrets must not leak through logs, errors or
  responses.

## 3. Threat actors and attack surface

Assume an attacker can reach the public endpoints of the hub. They may be:

- An unauthenticated network client.
- A malicious or compromised device, possibly with a valid
  manufacturer or identity certificate.
- An authenticated user of one tenant trying to reach another tenant.
- A holder of a valid but expired, revoked or narrowly scoped token.
- A linked third-party cloud sending cloud-to-cloud notifications.

Internal services (MongoDB, NATS, the gRPC links between services) are
trusted; the attacker does not control them.

### Device-facing CoAP endpoints (coap-gateway, DPS)

- Sign-up, sign-in, sign-out, refresh token and the device ID/owner check
  against the token and the certificate.
- Publishing and unpublishing resource links, resource content
  (CBOR/JSON), observations and notifications.
- Handling of commands sent back to the device, and of the device's
  responses.
- Connection lifecycle, keep-alive, concurrent requests and
  limits on connections and handshakes.
- DPS: manufacturer certificate validation, enrollment groups, the
  issued identity certificate, ACLs, cloud configuration and
  authorization codes.

### Public client APIs (grpc-gateway, http-gateway, cloud2cloud-gateway)

- JWT validation and the owner claim used to scope every query.
- Resource updates, creates, deletes, device metadata and pending
  commands.
- Event and resource streams (gRPC streaming, WebSocket) and their
  filters.
- Query parameters, path parsing, content types and large payloads.
- Cloud-to-cloud subscriptions and webhooks: callback URLs, signatures
  and event delivery (server-side request forgery).

### Token and certificate services

- m2m-oauth-server: client credentials, token claims and the scopes and
  owner it puts into tokens.
- certificate-authority: CSR validation, the identity in the CSR versus
  the token, revocation and signing records.
- JWT validation in `pkg/security/jwt` and the OpenID/JWKS key cache.

### Stores and event bus

- Query construction for MongoDB and CQL from request data
  (injection, missing owner filters).
- Event serialization, versioning and snapshot handling.
- NATS subjects built from device IDs, resource hrefs and owners.

### snippet-service

- jq expressions evaluated against resource data.
- Applying configurations to devices only of the owner of the snippet.

## 4. Vulnerability classes of interest

### Critical / High

- Cross-tenant access to devices, resources, events or configurations.
- Authentication or authorization bypass on any public API.
- A device acting as, or reading data of, another device.
- Issuing a certificate or token for an identity the requester does not
  own.
- Remote code execution.
- Remote denial of service of a service from a single unauthenticated
  client or device.
- Unbounded memory, goroutine or storage growth driven by remote input.
- Server-side request forgery through cloud-to-cloud callback URLs.

### Medium

- Denial of service that needs an authenticated user or device.
- Resource exhaustion that needs specific conditions.
- Information disclosure (other tenants' metadata, internal errors with
  secrets, tokens in logs).
- Panics triggered by remote input.
- Race conditions that corrupt or mix security-relevant state.
- Missing input validation with security impact.

### Low / Informational

- Hardening suggestions without a demonstrated exploit.
- Issues only reachable by an administrator with full configuration
  access.

## 5. Testing guidance

The image starts MongoDB (single-node replica set with TLS) and two NATS
servers (JetStream with TLS) and generates the test certificates and
keys:

```bash
test_env="$(.oss-scanner/test-env.sh start)" && eval "$test_env" &&
  go test -tags=test -p 1 ./identity-store/service/...
status=$?
.oss-scanner/test-env.sh stop
exit $status
```

Check the status of `start` before evaluating its output: if a service
cannot start, it prints nothing and the tests would run without the
environment. Keep the status for the end: `stop` succeeds anyway.

Use `-p 1`: the tests share fixed ports and databases.

Tests that need an OCF device simulator (iotivity-lite Docker images),
Docker itself or ScyllaDB (the `cqldb` packages) do not run in the image. To reproduce device behavior, write a
client with [go-coap](https://github.com/plgd-dev/go-coap) (see
`coap-gateway/test`), or use the in-process virtual
devices in `test/virtual-device`. The `test/service` package starts the
hub services in-process. Before it starts them it drops every MongoDB
database except `admin`, `config` and `local`, so run it only against
the disposable MongoDB that `test-env.sh` starts, never against a
database with data you want to keep.

Look into:

- The owner filter on every query and command path, starting from the
  JWT claims in grpc-gateway, http-gateway, cloud2cloud-gateway and
  coap-gateway.
- Device ID and owner checks in coap-gateway sign-up/sign-in and the
  handlers that publish, update and observe resources.
- CSR validation in certificate-authority and DPS.
- JWT validation, the key cache and token expiry handling.
- Fuzzing parsers of CoAP payloads, CBOR/JSON content, query parameters,
  jq expressions and cloud-to-cloud payloads.
- Limits on payload sizes, streams, subscriptions and pending commands.

When possible, write a minimal proof of concept as a Go test.

## 6. Scope and exclusions

The target is the code of this repository.

- Report vulnerabilities in dependencies (go-coap, the device library,
  MongoDB and NATS drivers) only with a concrete vulnerable use in hub.
  Issues in go-coap itself belong to that project.
- The mock OAuth server in `test/oauth-server`, test helpers and
  deployment examples are not production code; report them only if
  production code relies on them.
- Insecure settings that an operator has to enable explicitly (for
  example skipping certificate verification) are not vulnerabilities.
- The Helm chart and bundle images are in scope only for insecure
  defaults.
- Do not report theoretical issues without a credible attack and impact.

## 7. Reporting expectations

For every finding, include:

- Title.
- Affected service, package and file.
- Exact code location.
- Severity and why.
- What the attacker needs (network access, a device certificate, a
  user token).
- The attack scenario.
- A reproducible proof of concept where possible.
- Expected versus actual behavior.
- A minimal suggested fix.
- A regression test.

Prefer actionable findings over speculative ones, and report one finding
per root cause.
