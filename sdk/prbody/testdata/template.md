# Demo PR template

## Summary

<!-- one or two lines on the change -->

Observed: <!-- what was seen, and where -->
Contract: <!-- the document leaned on -->
User-facing: <!-- who could notice -->

## Risk

Risk: <!-- the hazard, or none with a reason -->

## Test plan

<!-- the checks that ran -->

## Proof of build

Proof of build: <!-- the job and its commit -->

## Docs

- [ ] One record holds the prose. Record: <!-- the file it lives in -->

## Code tier

- [ ] N/A — this PR does not touch `src/`
- [ ] **Exact values** asserted
- [ ] **Mechanism** tested by a mutant.

## Gate questions

1. **Is the new state stronger?** must be yes
2. **What does the old state catch that the new does not?** must be "nothing"
