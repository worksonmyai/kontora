---
id: tst-legacy
kontora: true
status: paused
pipeline: delivery
stage: checks
claimed_by: test-instance
path: $CHECKOUT
branch: main
created: 2030-01-02T03:00:00Z
graph_state:
  version: 2
  execution_id: delivery-run
  revision: 3
  definition_fingerprint: 2d67c197be72fcdfe20163cb853ef01d7d404482c457420f370269e90c6cfbe5
  visit_id: delivery-run.1
  visit: 1
  node_templates: {push: push}
  last_result:
    node_id: push
    visit_id: delivery-run.1
    invocation_id: push-run
    exit_code: 0
    outcome: complete
  transitions:
    - {from: push, port: complete, to: checks, revision: 2}
  wait:
    id: saved-checks
    kind: github/checks
    phase: pending
    execution_id: delivery-run
    node_id: checks
    visit_id: delivery-run.1
    requested_at: 2030-01-02T03:03:05Z
    deadline: 2030-01-02T04:03:05Z
    next_poll: 2030-01-02T03:05:05Z
    poll: 2m0s
    poll_count: 1
    worktree: $CHECKOUT
    repository: $REPOSITORY
    branch: main
    required_commit: $COMMIT
    delivery_commit_required: true
history:
  - stage: push
    agent: claude
    template: push
    workflow_execution_id: delivery-run
    definition_fingerprint: 2d67c197be72fcdfe20163cb853ef01d7d404482c457420f370269e90c6cfbe5
    node_visit_id: delivery-run.1
    invocation_id: push-run
    run_outcome: complete
    exit_code: 0
    started_at: 2030-01-02T03:01:00Z
    completed_at: 2030-01-02T03:03:05Z
    outputs:
      commit: {sha: $COMMIT, subject: Initial delivery}
---
# Wait for the reported delivery
