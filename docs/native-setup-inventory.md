# Pinned setup, hooks, and startup inventory

This records the behavior to account for before retiring the bundled helpers.
It is not an instruction to install or remove user configuration. The source
references below are immutable tags: agent-tools `v2.0.0` and agent-memory
`v1.13.11`. The isolated executable check used SHA-256
`94b24685a61de807b949b2ead7436317aa46397459c4ed0101754769839736df`
(agent-tools) and
`51ed8fc0dd4add07b582dff483b2d8cac63d314cc2ba67a2a8f2d57e7c87e942`
(memory). Its fixture and output are retained under
`target/setup-inventory-Ugd72wN5`; its home, state and XDG paths were isolated,
self-updates and gateway autosync disabled, and network proxies blocked.

## Setup surfaces

| Reference action | Paths and behavior |
| --- | --- |
| `agent-tools setup skill` | Detects Claude and Codex homes and writes their `skills/agent-tools/SKILL.md` files. Claude's frontmatter permits both helper commands; Codex has separate metadata. The body directs exploration, knowledge, comms and memory use. |
| `memory setup skill` | Writes identical `skills/agent-memory/SKILL.md` under `~/.claude` and `~/.agents`, without requiring agent detection. It also removes the old Gemini skill path. |
| Both `setup rules` commands | Detect Claude `CLAUDE.md`, Gemini `GEMINI.md`, and a Codex `AGENTS.md` (with `CODEX_HOME` precedence). They insert or replace their own marked blocks and make backups. Memory places its block after the agent-tools block. Memory rules also disable Claude automatic memory, Gemini `save_memory`, and Codex native memories in their settings; these preference side effects are distinct from guidance. |
| `agent-tools setup hooks` | Merges local event commands into detected provider settings and, if configured, synchronizes gateway-published hook files under agent homes. Removal unwires local entries but does not remove gateway-owned files. |
| `memory setup hooks` | Separately merges the memory per-turn command into detected provider settings; this is opt-in and excluded from `memory setup all`. It also removes a legacy script from the isolated home if present. |
| `setup all` | Agent-tools selects gateway, hooks, rules, skill. Memory selects gateway, rules, skill; hooks remain separately selectable in its interactive menu. Gateway setup has its own shared configuration and may prompt. |

The isolated combined install produced Claude and Gemini `settings.json`, Codex
`config.toml`, the three rule files with backups, two agent-tools skill files,
and the two memory skill files. In Claude and Codex, agent-tools registered
`SessionStart` and `UserPromptSubmit`; Gemini uses `BeforeAgent`. Memory
registered `UserPromptSubmit` for Claude and Codex and `BeforeAgent` for
Gemini. Claude hook timeouts are 10 seconds, Gemini's are 10,000 milliseconds,
and Codex entries omit a timeout. The installed commands use bare executable
names, not absolute paths. See `crates/agent-cli/src/cmd_setup_{skill,rules,hooks,menu}.rs`
and `memory/src/setup/{skill,rules,hooks,menu,hook_command}.rs` in the tags.

## Runtime contracts

- `agent-tools hook session-start` uses the payload's native `session_id` to
  render actor identity only; environment session IDs are not actor selection.
  `user-prompt-submit` extracts the first nonblank prompt among `prompt`,
  `user_prompt`, `userPrompt`, `message`, `input`, `text`, suppresses harness
  notifications, and adds actor identity, gateway patterns, and matching local
  knowledge. It fails soft. `AGENT_TOOLS_HOOK=off` disables it; default limit
  is five and the gateway pattern timeout defaults to two seconds, capped at
  ten. Session IDs from payload or provider environment drive best-effort
  per-project deduplication, not authentication. See `cmd_hook.rs` and
  `hook_session.rs`.
- Knowledge snippets carry the canonical identity and explicit authority,
  lifecycle including staleness, and verified/unverified trust. Repository
  authority ranks above gateway, then derived; lifecycle and recorded accesses
  affect selection. Deprecated entries are excluded. Authored and derived
  snippets have different value gates and excerpt budgets. The overall knowledge
  section is bounded; the session cache records injected identities. A native
  replacement must not infer authority or trust from a URI or silently flatten
  this provenance.
- `memory hook --agent ...` is fail-soft, reads the same prompt fields, and
  calls the same retrieval as `memory context` with cwd project boosting and
  global/project candidates. It prepends current project WorkingContext and a
  handoff hint. Empty or terminal input returns WorkingContext without loading
  a model; bad JSON or missing prompt emits nothing. Retrieval failure falls
  back to WorkingContext. `AGENT_MEMORY_HOOK=0|false|no|off` disables it.
  The output is a JSON `hookSpecificOutput` with the provider event name and
  `additionalContext`. See `memory/src/hook.rs` and `memory/src/main.rs`.
- WorkingContext is an authoritative per-project handoff, distinct from
  durable lessons: set, append and clear have their own lifecycle. The memory
  rules describe explicit project/global classification and conditional save
  guidance. Preserve existing records and scope rather than inventing a local
  mapping or claiming retrieval is available before the data path exists.

## Native mapping and remaining gates

Amux already registers MCP checkout and filesystem tools, has gateway task and
pattern APIs, and injects per-session MCP configuration into Claude and Codex
without installing a personal skill. `startupguidance` builds physical session
instructions; Codex preserves configured developer instructions, while other
MCP startup instructions are suppressed if desktop
provided guidance. `memory.StartupRecall` and `memory.TurnRecall` use the same
authenticated native retrieval path as explicit memory search. Startup uses
the bound project and decisions/conventions query; per-turn recall uses the
accepted prompt. Recall allows five results, a five-second deadline and a
10,000-byte rendered limit; errors produce no recalled text. Results label
bound-project, global and authorized prior-art scopes. No memory helper is
executed. Working context belongs to tasks and is not imported into memory.

Startup guidance now derives checkout and search hints from the assembled MCP
catalog. Managed Codex sessions receive native checkout/search hints only when
their Amux MCP binding is configured; unrelated MCP configurations do not gain
Amux guidance. Memory hints require a configured native gateway binding.
The shipped `skills/amux/SKILL.md` documents native CLI and MCP entry points.

The native worker adds selected task-checkout knowledge and active,
latest gateway patterns to automatic bound prompts, using only a current
authenticated cached checkout index for knowledge. This prompt context is
separate from native memory recall in `memory.TurnRecall`. That recall ranks
the bound project, global memory, and authorized prior art. The current task
holds working context; see [native capabilities](native-capabilities.md).
Helper retirement still requires completion of the remaining source imports,
configuration cleanup and packaged acceptance. Existing personal skills,
hooks, settings and legacy data are separate cutover concerns; do not remove
or rewrite them as an incidental consequence of startup. Legacy hook and skill
registrations must be retired through their owning configuration workflow
before the old commands disappear from that machine.
