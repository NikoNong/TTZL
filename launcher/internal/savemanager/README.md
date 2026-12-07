# Save manager

Go 1.19 standard library only. The save codec and import rules follow the audited
mobile `SaveZip96`, `SaveBridge94`, `SaveFormat150` and `OriginalProgress150`
implementations. The generated catalogs come from the pinned old Java catalog
and authenticated 2.9.6 StageSettings/CampaignSettings tables recorded in
`evidence/save-format-audit.json`.

The caller owns profile selection and the game lifecycle lock. Hold that lock
through `Apply`, `Restore`, `Recover` and game startup. Set `Options.IsRunning`
as an additional guard. Call `Recover(target, profileDir)` before starting a
game, and stop startup if recovery fails. A missing first-launch directory is
allowed. Export also requires the game to be stopped for a consistent snapshot.

`Preview` accepts a raw HQ or complete ZIP for Crownless. It recognizes contents,
retargets HQ identity to the desktop profile's valid UUID, seals the audited HQ
files to Crownless, preserves device-bound files and difficulty, and lists the
known personal sidecars that a complete ZIP will replace or remove. `Apply`
rechecks the target snapshot, creates and verifies an independent backup, then
writes through a durable transaction journal. Failed operations roll back; an
interrupted uncommitted operation rolls back during `Recover`. Backups are scoped
to target and absolute profile path. `Restore` verifies the backup archive and
file hashes and creates another backup before restoring it.

`ImportRequest.ExpectedSource` optionally binds a UI choice to Original or
Crownless contents. HQ magic, recognized legacy character extensions and
Crownless profile markers identify the source; external filenames do not.
Mismatches are rejected before an import can be applied.

For a complete original-to-original import, set `Destination: Original` and
`Operation: DirectOriginal`. This accepts one complete original ZIP with a
valid matching source UUID, requires the desktop original game to have initialized
its own UUID, and preserves that local UUID, update identity and `settings.cfg`.
It retargets valid HQ profiles to the local identity while preserving the original
magic and MD5 domain. Crownless HQs, legacy character extensions, test markers
and Crownless auxiliary files cannot pass as an original input. Full personal
sidecar replacement, automatic backup, stale-preview detection, transaction
recovery and restore use the same mechanisms as Crownless imports.

Original progress conversion requires a second complete original ZIP and an explicit
`OriginalCatalog`: `Catalog11181` or `Catalog296`. The ZIP's version-117 header
cannot prove which game edition created it, so callers must show the chosen
version and ask for a matching freshly exported baseline. Unknown target stage
IDs cause rejection. Known target stages whose meanings changed in 2.9.6 remain
unchanged; their old Crownless counterparts are ignored. Only completed source
stages on the audited migration list contribute stars and successor/chapter
unlocks. The stock Corps, identity, auxiliary files and reward data remain exact.
An intentional safety improvement over the phone implementation preserves unknown
fields in existing target stage records when increasing their stars. Personal
full-unlock test profiles cannot be converted back. `Apply` always rejects a
progress-export plan; `ExportMerged` returns a copy of the previewed ZIP for a separate
download, never writes either input or a live original profile.

Archive limits are 256 files, 32 MiB per file and 128 MiB total uncompressed.
Checks reject unsafe paths, links, Windows device names, case aliases, duplicate
members, local/central header filename mismatches, CRC failures and corrupt HQ
checksums. Files are selected only at the profile root and at the two audited Lua
state paths. The cache, external resources and unrelated application data are
never traversed. MD5 is used only because it is part of the game's save format;
it is not a signature or proof that the save has not been edited by its owner.

The exact manual battle slot companions `mcs1.meta`–`mcs6.meta`,
`mcs101.meta`–`mcs106.meta` and `mcs201.meta`–`mcs206.meta` are also included.
Their 32-byte `EW6MSV1\0` records, schemas 2 and 3, are required by the native
load menu; their reader, writer, grouping and slot UI code is identical in the
audited original 2.9.3, original 2.9.6 and Crownless 2.9.21 libraries. The schema
does not identify the game's version or prove the entire battle is compatible
across versions. Both slot files retain their bytes; `.meta.tmp` and other
metadata names are excluded. Battle `.sav` files are never HQ-sealed. Returning
progress to original keeps the baseline's slot pair and does not import a source
battle. `TTZL_SAVE_PROFILE` optionally enables a read-only export check against
an external original profile containing the `mcs101` slot pair.

Tests write only to `t.TempDir()`. Run `go test -p 1 ./internal/savemanager`.
Optionally set `TTZL_SAVE_FIXTURE_DIR` to the external attachment directory to
read the three supplied real archives, verify their checksums, exercise the
starter's no-change progress merge and reject the personal test archive. The
tests never copy personal fixture data into the repository. These checks are
codec and transaction tests, not a claim of mobile or in-game acceptance of a
newly merged progress state.
