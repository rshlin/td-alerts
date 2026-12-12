# 0005. Stub-first testing

Status: accepted

The real Twelve Data API is used only by the final end-to-end run. Everything else runs against
`internal/tdstub`, a local server that replays the recorded samples in `testdata/twelvedata/` (REST and
WebSocket, with fault injection and a time shift).

- Tests use `testing` and `httptest` only: no testify, no mock generators.
- `app/**` never imports the stub (`app-no-stub`), and the stub never imports `app` (`stub-no-app`), so
  it stays an independent reference of the vendor's behaviour.
- Samples are local only and git-ignored; tests that need them `t.Skip` with a clear message.

Consequence: tests are fast, repeatable and spend no credits, and a vendor quirk is fixed once, in the stub.
