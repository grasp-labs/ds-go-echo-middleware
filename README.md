# ds-go-echo-middleware

![Build](https://github.com/grasp-labs/ds-go-echo-middleware/actions/workflows/ci.yml/badge.svg)
[![Go Report Card](https://goreportcard.com/badge/github.com/grasp-labs/ds-go-echo-middleware)](https://goreportcard.com/report/github.com/grasp-labs/ds-go-echo-middleware)
[![codecov](https://codecov.io/gh/grasp-labs/ds-go-echo-middleware/branch/main/graph/badge.svg)](https://codecov.io/gh/grasp-labs/ds-go-echo-middleware)
[![GitHub release](https://img.shields.io/github/v/release/grasp-labs/ds-go-echo-middleware)](https://github.com/grasp-labs/ds-go-echo-middleware/releases)
![License](https://img.shields.io/github/license/grasp-labs/ds-go-echo-middleware?cacheSeconds=60)

Reusable middleware components for Go applications using Echo — including structured authentication, token exchange, request auditing, and request ID propagation, with support for Kafka-based event logging.

## Installation & Usage

See [docs/middleware-guide.md](./docs/middleware-guide.md) for how to use Middleware.

The token rules it implements are `identity-server`'s contracts, in its
`docs/contracts/`: `API-Auth-Middleware-Contract.md`,
`JWT-Auth-Middleware-Key-Rotation-Contract.md` and `Token-Exchange-Contract.md`.
This repository keeps no copy.

## Logging

Shared JSON logging includes request and job correlation, HTTP completion and
panic logs, and GORM query logging. See the [logging setup](docs/middleware-guide.md#logging)
for the shared logger, existing logger adapter, and service configuration options.

## 🚀 Features

### 🧠 Request ID Middleware

- Normalizes request and session IDs to lowercase UUIDs in response headers and request context; generates UUIDv4 IDs when missing or invalid.
- Makes request tracing easy across services and middleware. 
- Should be the first middleware in the stack to run.

### 🔑 JWT Authentication Middleware

- Accepts only RS256 tokens that the environment's IdP signed for this service: the key comes from the IdP's JWKS by `kid`, and `aud` must name the service's resource id (or, for users and apps at a service that is also on the old domain, that domain).
- Holds key-bound tokens (`cnf.jkt`) to their key with DPoP (RFC 9449).
- Puts the claims and a normalized principal on the request context (`requestctx`).

### 🔁 Token exchange

- `exchange` swaps the caller's token for one addressed to the next service (RFC 8693), authenticated by the workload's own identity (`exchange/awsidentity`), with no stored secret.

### 🧾 Audit Middleware

- Emits detailed request/response audit logs to Kafka.
- Captures request ID, user identity, headers, and payload (for mutating methods).

### 🧾 Usage Middleware

- Skips billing usage when a handler returns an error or an HTTP status of 400 or higher.
- Emits usage entry logs to Kafka for the purpose of billing usage. Captures RequestID, TenantID, used Memory and Time. Support X-OwnerID header for cost allocation.

### 📤 Kafka Integration

- Sends structured authentication events to a Kafka topic.
- Fully decoupled via an interface-based producer abstraction.

See [docs/kafka-integration.md](./docs/kafka-integration.md) for example of how to integrate with data streaming platform.

### ✅ Interfaces

This project uses clean interfaces for dependency injection:

Logger: structured logging with context support
Producer: Kafka producer interface
Config: provides ProductID, Issuer, ResourceID, etc.
You can plug in your own implementations or mocks.

See [docs/examples/interface-example-config.md](./docs/examples/interface-example-config.md) for example of satisfying the config interface.

## 📦 Dependencies

- Echo – Web framework
- Kafka Go – Kafka integration
- golang-jwt – JWT parsing/validation

## Tests

### Unit test

To execute all tests recursively, call

```bash
go test ./... 
```


To execute test in single directory, call

```bash
go test ./folder/subfolder
```

Add verbosity by flag `-v`
