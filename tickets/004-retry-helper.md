# Add a retry helper that reuses the shared backoff
Scope: targets/go

Add a new package `targets/go/retry` with
`Do(ctx context.Context, attempts int, fn func() error) error`. It calls `fn` until it succeeds,
`attempts` is used up, or `ctx` is cancelled (return `ctx.Err()`). Between attempts, wait for
`backoff.Exponential(attempt, 10*time.Millisecond, time.Second)` from
`targets/go/internal/backoff`; don't write a second backoff. Make the wait injectable so tests
don't sleep. Add table-driven tests, and make `bazel test //targets/go/...` pass.
