# Competitive objectives

| Document control | Value |
| --- | --- |
| Internal document revision | rev.3 |
| External document version | 1.0.0 (document edition) |
| Last edited | 2026-12-25T00:59:04Z |
| Status | Planning baseline |

Provide provider-independent engineering governance without duplicating repository hosting. Make merge blockers actionable, keep approval evidence revision-bound, prevent unsafe concurrent merges, preserve audit portability, and optimize code review for mobile accessibility. Require tests for stale approvals, revocation, policy changes, failed checks, queue restart, provider outage, import/export and restore. No advertising, paywalls or tracking by default.

## Alternatives to study

GitHub, GitLab, Gerrit, Graphite, Forgejo, Review Board, Phorge and Mergify. This list sets a direction for research. Competitor research and benchmarks remain outstanding, so nothing here claims that Review matches or beats them.

## Measurable objectives

| Objective | Met when | Today |
| --- | --- | --- |
| Clear merge blockers | Every refusal gives its rule and reason | Reasons work in the engine and API; no interface shows them |
| Your turn, at a glance | A person sees every change that needs them, and why | Works in the API; no interface shows it |
| Approvals tied to exact code | No approval survives a new commit, and no objection is lost | Tested |
| Honest human and AI roles | An agent can never record a human approval | Tested |
| History you can trust | A rewrite is found from another machine | Tested for history, not yet for rules |
| Full review on a phone | A review can be finished on a phone with accessibility tests | Not started |
| No lock-in | Reviews move between servers without losing decisions | Not started |
| Safe merge queues | No unauthorized merge under concurrent changes or failure | Not started |
