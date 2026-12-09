# T-P6c progress (temporary; deleted when the task ends)

Design: plans repo `rewrite/rewrite.P6-FIXTURE.md`, section 7 rows G1, G2.
Base: v1.0.8 (d2e0dee), branch `wn/fixture`.

- [x] G1: package `e2e/fixture` (interfaces, sentinels, `Fixture.DeleteAccount`),
      SQL backend `e2e/fixture/sqlstore`, `ScenarioBot.Fx`, deprecated `*sql.DB`
      helpers delegate to sqlstore statements. Unit tests on a scripted
      `database/sql` driver (`e2e/internal/fakesql`).
- [x] G2: lazy optional stores, `NewScenario`/`OpenTestDBs` open only Accounts,
      `ErrNotConfigured` -> `HarnessFailf`, scenario-scoped world handle.
      A store is off when its `E2E_*_DSN` is set to ""; spawn helpers keep
      degrading (G2 row), State read helpers fail fast.
- [x] AC e2e compile check: copy of `D:/_WOW/ac-wt/intramap-v2/e2e` (48267461c)
      in `D:/_WOW/AzerothGhost-wn-check/e2e` with a `replace`; `go vet` with and
      without `-tags e2e` clean, `go build -tags e2e` OK, pure tests pass.
