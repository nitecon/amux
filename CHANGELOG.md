# Changelog

## v0.21.1 — 2026-12-29

- Preserve explicit machine and provider routes when a user comment or desktop **Nudge** recovers stalled or disappeared work, and keep already queued, unowned tasks on their existing route when commented or nudged.
- Document task nudges, comment routing, reopening, and checkout-report routing behavior.

## v0.21.0 — 2026-12-29

- Open a changed file's diff from the commit details in the desktop Git view.
- Diff pending changes more reliably. Untracked files are listed individually, files can be diffed before the first commit, and odd file names, renames and copies show the correct patch.
- Task detail uses chat-style tabs with a dedicated settings section. Output run buttons stay available after loading more runs.
- Copy question text and suggested answers.
- A user comment on a task wakes its worker. Commenting on a completed or user-review task, or selecting **Nudge** in the desktop task detail, reopens it and can restart work. Delegated source tasks are not reopened.

## v0.20.0 — 2026-12-29

- Browse branch history as a commit graph in the desktop Git view. Page through history and changed files, see committers, and filter branch references grouped by remote.
- Read task details and execution output in separate tabs.
- Use the redesigned Files view with a right-hand tree and contracting tabs. Long file headers truncate, active tabs stay visible, and tab actions preserve scrolling.

## v0.19.0 — 2026-12-29

- The desktop Issues page lists delegated tasks that have no eligible runner. Task views show which projects are involved.
- Map existing gateway projects to local Git repositories from the workspace. Expand folders inline in the Files tree.
- Clean primary checkouts on their default branch can pull updates periodically. Linked worktrees are skipped.
- Tasks in oversized repositories can use the primary checkout. Review and handoff instructions include the commit to inspect.
- Projects can queue a release task after outstanding work and pending automatic reviews finish.
- Submit a new task in one click after a previous submission. Selecting a project or status resets the desktop task filters.
- Resolved chat notices fade. Finished tasks stop delivering pending notices and adoption prompts.
