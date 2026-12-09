# T-P6c progress (temporary; deleted when the task ends)

Design: plans repo `rewrite/rewrite.P6-FIXTURE.md`, section 7 rows G1, G2.
Base: v1.0.8 (d2e0dee), branch `wn/fixture`.

- [x] G1: package `e2e/fixture` (interfaces, sentinels, `Fixture.DeleteAccount`),
      SQL backend `e2e/fixture/sqlstore`, `ScenarioBot.Fx`, deprecated `*sql.DB`
      helpers delegate to sqlstore statements. Unit tests on a scripted
      `database/sql` driver (`e2e/internal/fakesql`).
- [ ] G2: lazy optional stores, `NewScenario`/`OpenTestDBs` open only Accounts,
      `ErrNotConfigured` -> `HarnessFailf`, scenario-scoped world handle.
- [ ] AC e2e compile check in `D:/_WOW/AzerothGhost-wn-check/e2e`.
