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
verified all 36 batches through non-counting reads. Live retry returned all
2,969 unchanged and verified all 36 batches. Independent reconciliation matched
current scopes, bodies, types, tags, timestamps, IDs, client links, and source
access contributions. A rebuild projected all 4,539 active native memories
without conflicts. Live cross-device acceptance and source cleanup remain
separate gates. Source stores have not been removed.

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
The user approved a direct temporary SRE agent, rather than a persistent SRE
delegation. SRE's 177 observations and 178 Git versions were imported and pushed
to its main branch at `c64cd8e9fa9c716c026d37d9d624f94150d03450`. Independent
current-data and Git-history checks passed, and an identical retry changed
nothing. SRE has no configured CI workflows or checks.

The other 162 observations have accepted owning-project delegations constrained
to Linux, where their source stores reside. The latest native session inventory
found no enrolled Linux sessions for these ten projects. Queued delegation is
not evidence of execution or completed import.

## Installed guidance and release transition

The inspected Linux host's legacy memory prompt hooks were removed from Claude
and Codex using `memory setup hooks --remove` after the native memory import
and retry verification. Independent semantic comparison confirmed only the two
generated hook groups and empty containers were removed; unrelated settings
and original file permissions were preserved. Protected backups remain private.
This is a local configuration cleanup, not fleet deployment.

Legacy agent-tools skill files and hooks still require their owning cleanup;
the installed agent-tools version has no skill removal command. The shipped
Amux skill and enrolled-session MCP instructions describe the native tools.
Two active dream-related cron entries also depend on the old applications;
their owners must retire or replace those jobs before deleting the binaries.
The installed guidance audit does not cover other fleet machines.

Helper-retaining updaters require the old helper payload. Use the official installer
for the first helper-free release, as described in [updates](updates.md).
The user performs fleet installs and restarts. Publication, installed revisions,
and both providers' actual task/review/handoff/later-work execution require
their own evidence before the native goal can close.
