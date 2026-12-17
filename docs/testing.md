# Testing and local commands

[Documentation index](README.md) · [Repository entry](../README.md)

`scripts/check.sh` runs the same checks as CI: `go vet`, race-enabled tests,
glippy, govulncheck and gosec; `API_BASE=<commit> scripts/check.sh api`
checks API compatibility. CI also runs a 2s fuzz smoke for each of the five
fuzz targets.

Real providers require `POSTGRES_URL` and `VALKEY_ADDR`; CI supplies
PostgreSQL and Valkey service containers without a test tag. Direct
unconfigured Go tests skip those providers, so they do not establish backend
qualification. Benchmarks run with `go test -run '^$' -bench . -benchtime=100x`
over the root, `./memory` and `./valkey` packages.
Real integration tests also run a two-runtime fleet through PostgreSQL
durability and Valkey invalidation. Fuzz targets
cover codecs, imports, stored bytes, scopes, and cached snapshot envelopes;
property tests cover precedence and isolation; race tests cover registries,
providers, snapshots, refreshes, and watchers. Kubernetes simulations exercise
multi-replica invalidation delivery, loss, reordering, periodic repair, and
graceful drain without requiring a cluster.

The registry workload stresses synchronization without asserting business
outcomes; the snapshot characterization uses sequential writes and verifies
captured value/version stability. The selected lifecycle tests assert startup
joining and permanent closure. Do not present the first two as a concurrent
snapshot-coherence proof.

See [contributor verification](../CONTRIBUTING.md#verification) for
standalone tests and disposable-cache sessions.

Choose the next guide in the [documentation index](README.md)
or return to the [repository entry](../README.md) for installation and ownership.
