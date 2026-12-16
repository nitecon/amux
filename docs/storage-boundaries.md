# Storage boundary follow-ups

Keep database queries, constraints, transactions, and durable writes in
`storage`. Application packages decide which records to write. Decisions that
depend on mutable state need a consistent transaction snapshot or a write
guarded by the state or revision used to make the decision.

## Task writes

- [Task creation and routing](../storage/task_create_routing.go) combine target
  lookup, OS eligibility, project binding, and owner selection. Move those
  decisions into the task layer. Keep task insertion and outbox writes atomic.
  Include internal producers such as schedules, review tasks, and specifications
  when migrating the shared task writer.
- [Assignment](../storage/assignment.go), [metadata](../storage/task_metadata.go),
  [handoff](../storage/task_handoff.go), [reassignment](../storage/task_reassignment.go),
  and [delegation](../storage/task_delegations.go) also apply task policy.
  Preserve owner, registered target, and workflow-state checks at settlement.
- [Goal normalization](../storage/tasks.go) is shared by task, worker,
  conversation, and routing operations. Move it together with its remaining
  storage call sites so persistence can receive normalized goals.
- [Schedule settlement](../storage/task_schedules.go) still decides whether a
  run is missed, blocked by overlap, skipped for an archived project, or should
  create a task. Move those decisions with task creation and keep the task,
  schedule cursor, and run outcome in one commit.

## Event and security workflows

- [Event admission](../storage/router_events.go) uses the FISM registry to
  validate and schedule events. Move admission decisions to FISM while
  preserving atomic journal and outbox writes, UID deduplication, and
  post-commit publication. The gateway runtime should own the
  [event bus](../storage/store.go) and preserve cursor replay.
- [Notification reconciliation](../storage/router_native_delivery.go) and
  [notifier routing](../storage/router_notifier.go) choose eligible receivers
  inside storage. Move those decisions to controllers. Persist the selected
  receiver and settle delivery with the existing state guards.
- [Certificate authorization](../storage/security_authorize.go) and
  [TLS identity rotation](../storage/profile_server_identity.go) combine
  authentication policy with durable credential updates. Move rotation and
  authorization policy to auth or gateway. Preserve serial and revocation guards and
  atomic identity manifest replacement.

## Related package boundaries

- [Tool approvals](../tasks/submission/tool_approvals.go) match conversation
  events and persist device rules alongside submission preferences. Give
  approval policy its own owner while preserving the shared preference file,
  its lock, and its existing format.

Use `go list -f '{{.Imports}}' ./storage` to track remaining production
dependencies. Where an import is used for both policy and record types, move the
policy first, then map durable records at the caller boundary.
