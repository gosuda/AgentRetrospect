# Delegating engineering judgment to coding agents

The [interaction retrospective](../artifacts/gosunuts/2026-12-28.md) raised a question: when a developer keeps asking for simpler code, are they asking for fewer functions, clearer ownership or something else? A repeated phrase alone cannot decide that. Look for the case where they chose to keep an abstraction.

**Give the agent the outcome, the context and the authority boundary.** Leave room to choose the method. A useful answer may be an explanation rather than a change to the way anyone works. The examples here are options, not a policy or a checklist.

## Decide where each rule belongs

| Kind of decision | Where it belongs | Example |
| --- | --- | --- |
| Stable engineering preference | Short, shared agent instructions | Reduce what callers must understand, not the line count. |
| Project-specific constraint | Existing project instructions or architecture decision record (ADR) | The connection manager alone owns reconnect state. |
| Observable invariant | Tests, static checks or CI | A fresh client connects without a refresh. |
| Suspected recurring problem | A project-scoped AgentRetrospect experiment | Does checking the first connection reduce repeat failure reports? |

Use the most reliable mechanism available. A test can enforce first-connection behavior; it cannot decide whether an abstraction is worth keeping. Do not duplicate the same rule in several instruction files. If a general preference conflicts with a documented contract, preserve the contract and raise the conflict rather than silently changing it.

## Give the agent a decision, not a prohibition

**Example: should a wrapper stay?** Compare the same caller doing the same job with and without the wrapper. Identify what the caller must know, which component owns the state, and what could go wrong in each version.

- **Remove:** an internal accessor forwards a configuration field unchanged, and no caller relies on it as a boundary. Check callers first.
- **Keep:** an address method returns the listener's actual bound address. Returning the configured address instead would be wrong when the OS assigns a port.
- **Move:** several callers coordinate connection retries. Put the transition on the component that owns the connection state rather than copying it into every caller.
- **Stop:** the proposed change saves lines but does not remove a concept, prevent a failure or make a likely future change easier. Leave it alone.

The same reasoning applies to file splits and interfaces. Keep independent responsibilities separate even if that requires more than one useful abstraction. Preserve validation at external boundaries; remove internal checks only when an enforced invariant makes the state impossible.

## Run a change from request to evidence

For a routine task, the following can fit in a single request. Larger changes can use a versioned issue or plan linked to the relevant ADR. Do not create a separate plan merely to restate a small request.

> **Outcome:** A fresh client connects on its first request.  
> **Preserve:** Existing reconnect behavior and the public API.  
> **Proof:** Exercise a new client before any refresh, then check reconnect separately.  
> **Authority:** Local patch and verification only.

The developer can now delegate the implementation without deciding how many files to touch, which tools to use or how many reviewers to involve. A change that alters reconnect behavior needs a decision; a reversible implementation choice within the existing contract usually does not. If a fresh client is unavailable, report exactly what could be verified. Local authority ends before publication.

### Choose evidence that can disprove the claim

| Claim | Useful evidence | Insufficient by itself |
| --- | --- | --- |
| A runtime bug is fixed | The reported failing scenario now succeeds under the relevant conditions | Compilation |
| A refactor preserves behavior | Relevant contract and caller checks, including meaningful edge cases | Fewer files or functions |
| A UI renders correctly | Inspect the affected screen and exercise the interaction | A successful bundle build |
| A performance change helps | Comparable before/after measurements on the same workload | A plausible optimization |
| CI passed | Successful required checks for the candidate revision | A green run on an earlier revision |

Automate stable checks in the repository's existing workflow. Use focused checks locally and broader checks in CI where appropriate. Avoid universal line limits, deletion quotas or a mandatory number of reviewers: they reward the appearance of simplicity rather than a reduction in maintenance cost.

## Decide what is worth keeping

An old request to remove a compatibility wrapper and a later request to support older clients may express the same principle: keep internal structure simple while preserving public behavior. Check who depended on each contract. The date alone cannot tell you whether a preference changed.

Use [conversation exploration](../README.md#cli-reference-6-domain-commands--mcp) to read the exchanges before choosing a category. If the evidence suggests an unusual distinction, such as `contract-scope=external`, label only the material needed to examine it. An observation can stand on its own. A saved finding points back to the evidence; a developer-approved plan affects future handoffs. Neither needs to become a permanent project instruction.

Write down the reason for a decision when the implementation cannot explain it. For example, a test can show which versions interoperate, but it may not explain why a partner cannot upgrade yet or when the compatibility layer can be removed.

### Optional experiment: verify the original symptom

Use one project with comparable bug fixes. Start with the previous 20 eligible fixes and the next 20 after the rule is applied. If fewer are available, report the smaller sample. Keep the agent and task mix comparable, and avoid changing the review process at the same time.

**Trial rule:** Before claiming a fix, show evidence for the reported failure condition. If the environment is unavailable, identify the missing check and narrow the claim.

For each fix, record a local task reference, whether the rule was applied, the check performed, and whether the same symptom was reported within seven days. Count each fix once. Separate unresolved or unobservable outcomes from verified successes. Review the raw counts and the cost of extra checks; a lower repeat-report rate alone is not proof of improvement.

Classify interventions before judging them. Corrections, repeated failures and redundant confirmations are candidates for reduction. New scope, genuine product decisions and required authorization are not. If the rule helps, keep it in the brief or turn a stable invariant into a regression test. Retire guidance that adds ceremony without changing outcomes.

## Where DStack fits

[DStack](https://github.com/gosuda/dstack) describes an outline-driven methodology and publishes standalone prompts. [The Dalcom Skills](https://github.com/gosuda/The-Dalcom-Skills) contains the installable workflows. They are different adoption choices. The following is a reading of the linked sources on December 28, 2026, not a benchmark of installed agents.

**Recommendation: reuse individual workflows, not the entire standalone prompt.** An external description of the developer's habits is a useful hypothesis. It can capture good judgment, but it can also reproduce compensating behaviors that were necessary only because earlier agents missed something.

| Reviewed source | Useful part | Limit for this workflow |
| --- | --- | --- |
| [DStack philosophy](https://github.com/gosuda/dstack/blob/main/PHILOSOPHY.md) | Make intent, invariants and checks traceable to an agreed outline. | Reserve versioned plans and formal approvals for changes that need them. A local fix often needs only the four lines above. |
| [Minimal prompt](https://github.com/gosuda/dstack/blob/main/MINIMAL_PROMPT.md) | Inspect coupling, prefer small changes and test real boundaries. | Even this version mandates English responses, specific tools and six design checks before coding. Those choices are not universal engineering principles. |
| [DStack guide](https://github.com/gosuda/The-Dalcom-Skills/blob/main/plugins/dstack-core/skills/dstack-guide/SKILL.md) | Routes work to a suitable skill without executing it; routine decisions are autonomous within scope. | Do not assume the standalone prompt's ask-first policy describes every installed skill. |
| [Verification before completion](https://github.com/gosuda/The-Dalcom-Skills/blob/main/plugins/dstack-core/skills/verification-before-completion/SKILL.md) | Match a specific claim to fresh evidence after the final change. | Start here for the pilot. Name the runtime scenario, not merely the build command. This read-only check does not implement a repair. |
| [Tasty abstraction](https://github.com/gosuda/The-Dalcom-Skills/blob/main/plugins/dstack-core/skills/tasty-abstraction/SKILL.md) | Compare the same caller with and without each abstraction. | Its classification branch selects at most one winner across the review. Scope it to one responsibility and treat the result as advice, not permission to delete other boundaries. |
| [Autodecide](https://github.com/gosuda/The-Dalcom-Skills/blob/main/plugins/dstack-core/skills/autodecide/SKILL.md) | Apply named preferences to routine decisions within the session while preserving approval boundaries. | Voting and a decision ledger add work. Use it when several real alternatives recur, not for every local edit. |

Keep the upstream skills unchanged where their contracts fit. If a mandatory rule conflicts with the task, choose a narrower workflow or write a small local decision rule instead of stacking contradictory instructions. Review the installed revision before relying on a skill; the linked upstream files can change.

