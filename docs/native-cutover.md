# Native cutover verification and owner dependencies

The native implementation owns code tools in `tools/`, memory in `memory/`,
and persistence CRUD in `storage/`. Task working context and Git history are
separate from durable memory. Legacy helpers are retained only as pinned test
oracles, outside production packages and execution paths.

## Current memory import

The December 9 source inventory contains 3,159 current memories. The approved
mapping excludes 190 source identities: 94 content/type conflicts, 88 timestamp
metadata conflicts, seven deleted source identities and one already deleted
destination identity. The 182 conflicting native records were removed through
authenticated, revision-checked deletion plans. Their source counterparts must
remain excluded on retries.

Four older current snapshots require a narrowly supported conversion from
matching current relational data. Original bytes are hash-verified; the import
receipt distinguishes the original and effective hashes. No historical
revisions or duplicate original snapshot bodies are added to live memories.

A private destination simulation accepted 2,969 records: 611 new records and
2,358 explicit mappings. A repeated pass returned all 2,969 unchanged. The
authenticated live import then returned the same creation/mapping counts and
verified all 36 batches through non-counting reads. Live retry, cross-device
verification and source cleanup are separate gates. Source stores have not
been removed.

## Knowledge owner dependencies

The bounded local inventory contains 339 durable observed knowledge resources
in other projects. Amux's own legacy knowledge preview selects no durable
observations; its source files, symbols and synthesized indexes are rebuildable.
Each repository owner must handle its own Git-backed import and verify retained
resource identities, relationships, metadata, access contributions and retries.
Do not modify another checkout from the Amux migration.

| Owner | Observations |
| --- | ---: |
| sre | 177 |
| x | 4 |
| xlauncher | 27 |
| agent-gateway | 41 |
| agent-memory | 11 |
| agent-tools | 19 |
| cmux-gtk | 6 |
| cmux-linux | 3 |
| marketmanager | 5 |
| starxapi | 22 |
| udp-director | 24 |

This is a local inventory, not proof of every device's source state. Source
stores remain read-only until their owners verify the corresponding imports.
The user requested a direct temporary SRE agent, rather than a persistent SRE
delegation, for operational investigation.

## Installed guidance and release transition

The inspected Linux host still has legacy memory prompt hooks in Claude and
Codex settings and legacy agent-tools skill files. Their owners must remove
those generated entries without deleting unrelated hooks or preferences.
`memory setup hooks --remove` is the supported memory hook removal operation;
the installed agent-tools version has no skill removal command. The shipped
Amux skill and enrolled-session MCP instructions describe the native tools.
The installed guidance audit does not cover other fleet machines.

The v0.13.1 updater requires the old helper payload. Use the official installer
for the first helper-free release, as described in [updates](updates.md).
The user performs fleet installs and restarts. Publication, installed revisions,
and both providers' actual task/review/handoff/later-work execution require
their own evidence before the native goal can close.
