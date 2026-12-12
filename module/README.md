# Dataset-only Redis module prototype

The module runs the Arrow Flight dataset service inside a self-managed Redis
process. It serves the same PATH descriptors, dataset tickets, column and batch
projections, listing and drop action as the standalone server. It reads and
writes the existing Arrow IPC dataset format in Redis DB 0, including reads of
legacy LIST-backed generations. The gRPC listener uses `127.0.0.1:8815` by default.

The module opens the generation hash once per read page and retrieves the
fields through `RedisModule_HashGet`. It copies the returned strings into Go
after releasing the Redis lock and frees the Redis strings together. Other
operations use `RedisModule_Call`. Arrow encoding and gRPC streaming run
outside the Redis lock.

## Build and load

Docker builds the module and downloads its Go dependencies.

```sh
make module
```

The output is `bin/redis-flight-module.so`, a Linux shared library for the
Docker build architecture. On a matching Redis host, add this to `redis.conf`
with the absolute path to the library and start Redis. The port argument is
optional.

```text
loadmodule /absolute/path/to/redis-flight-module.so 8815
```

Use a dedicated standalone Redis instance with trusted local clients. The Flight
endpoint runs without authentication or TLS, and dataset operations execute
with module privileges. Flight SQL, Redis Cluster and replicas are outside the
prototype's scope. Redis restart is required to remove or replace the module.

## Benchmark

```sh
make module-benchmark
# Or change the number of trials and operations per workload.
make module-benchmark BENCH_REPS=5 BENCH_TIME=30x
```

The harness starts a fresh Redis 8.6.2 for each trial and tests one configuration
at a time. Both configurations use separate Flight client processes and
loopback gRPC in the same Linux container. The standalone server uses loopback
Redis TCP, while the module invokes Redis directly. With persistence disabled,
each trial times uploads, full reads and one-column reads of the existing
100,000-row, 10-column numeric and mixed datasets. The smoke test checks both
endpoints with existing and newly written dataset generations.

### Full-read profile

Separate six-second CPU profiles and phase timers covered the numeric and mixed
full-read workloads. The original module spent 30–38% of sampled CPU time in
the Redis command bridge. Timing the original `HMGET` calls put Redis command
execution at 1.00–1.37 ms per call, copying the RESP reply into Go at
0.41–0.43 ms, and parsing at about 0.006 ms. Native hash access reduced the
lookup phase to 0.16–0.18 ms. Copying the field values into Go took
0.32–0.34 ms, and freeing the Redis strings took about 0.008 ms.

### Prototype benchmark on the original baseline

Apple M4 with Docker Desktop Linux ARM64, Redis 8.6.2 and Go 1.26.12.
Five trials per configuration, 30 sequential operations per workload per
trial. The table shows the median of each trial's mean elapsed time, measured
from the Flight client. Positive changes mean higher elapsed time.

| Workload | Standalone | Module | Change |
| --- | ---: | ---: | ---: |
| Upload, numeric | 8.02 ms | 7.47 ms | −6.8% |
| Upload, mixed | 9.94 ms | 10.95 ms | +10.2% |
| Full read, numeric | 6.56 ms | 8.55 ms | +30.5% |
| Full read, mixed | 9.41 ms | 13.25 ms | +40.9% |
| One-column read, numeric | 1.10 ms | 0.97 ms | −12.2% |
| One-column read, mixed | 1.20 ms | 1.23 ms | +2.3% |

The module removed dataset payloads from the Redis TCP connection. The
standalone transferred 8.0–11.8 MB of Redis TCP data per full read, yet had
lower median full-read latency. These runs measured one client against an
otherwise idle Redis. Redis's CPU counters include the Flight server in module
mode. The standalone Flight process's CPU is outside those counters.

### Prototype benchmark after native hash reads

The rerun used the same hardware, Redis version, datasets, trial count and
operations per trial. The standalone column was measured again alongside the
optimized module. The change column compares the module with its original
results above.

| Workload | Standalone rerun | Original module | Optimized module | Module change |
| --- | ---: | ---: | ---: | ---: |
| Upload, numeric | 8.22 ms | 7.47 ms | 7.62 ms | +1.9% |
| Upload, mixed | 10.34 ms | 10.95 ms | 10.72 ms | −2.2% |
| Full read, numeric | 6.52 ms | 8.55 ms | 6.34 ms | −25.9% |
| Full read, mixed | 8.33 ms | 13.25 ms | 8.18 ms | −38.2% |
| One-column read, numeric | 1.07 ms | 0.97 ms | 0.89 ms | −8.1% |
| One-column read, mixed | 1.20 ms | 1.23 ms | 1.03 ms | −16.6% |

Full-read medians were within 3% of the standalone server. These trials
measured one client at a time on an otherwise idle Redis. Native hash field
lookups bypass Redis command accounting, so the lower `redis-cmds/op` after
this change reflects command dispatches only.

### Redis Arrow module comparison

A separate scratch build tested Redis 8.12.0 with the Redis Arrow module at
`6603663` and, for SQL, the Redis ADBC driver at `7c0cfbb`. The existing
in-process dataset prototype ran alongside the Redis Arrow module. The
whole-batch path used a benchmark adapter that stored each IPC batch as a
Redis string and reused the dataset service’s whole-batch reader.

| Dataset read | In-process column HASH | Whole-batch `ARROW.GET` | Same batches via `GET` |
| --- | ---: | ---: | ---: |
| Numeric, all columns | 5.10 ms | 4.83 ms | 4.68 ms |
| Mixed, all columns | 6.83 ms | 6.93 ms | 6.47 ms |
| Numeric, one column | 0.79 ms | 2.77 ms | 2.57 ms |
| Mixed, one column | 0.69 ms | 4.20 ms | 3.84 ms |

The Arrow-backed Flight SQL scans took 311 ms for all columns and 103 ms
for one column. The native backend took 295 ms and 95 ms with the same
driver. Each result is the median of five single-client runs on 100,000 rows.
This PR uses the existing column HASH layout and native module hash reads.
