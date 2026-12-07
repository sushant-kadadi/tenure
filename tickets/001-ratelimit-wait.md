# Add a blocking Wait(ctx) to the rate limiter
Scope: targets/go

`targets/go/ratelimit` only has non-blocking `Allow()`. Add `Wait(ctx context.Context) error`
that blocks until a token is available or the context is cancelled (return ctx.Err()).
Must be testable without real sleeping: inject the clock/sleep. Add table-driven tests.
