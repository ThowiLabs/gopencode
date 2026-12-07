# Seed skills (first-run install only)

This directory is the **install source** for the skills gopencode
ships — it is NOT the live skill set. The binary embeds it
(`//go:embed`, skills_seed.go) and, on the first run, copies the
skills that are not yet recorded as installed to
`~/.gopencode/skills` as normal files, plus the commands to
`~/.gopencode/commands`. From then on the installed copies
are the real thing: the user can edit or delete them, and a deleted
skill is never recreated — the install is recorded in settings.json
as `skillsSeeded: {version, installed: [ids...]}`. A newer seed
version only installs ids that are new. Deleting settings.json
entirely DOES reinstall the seed (the record of what was installed
is gone; skills whose directory still exists are left untouched,
never overwritten).

## Source

ponytail-pro v3.0.0, a Claude Code plugin by Siete, based on
DietrichGebert/ponytail, MIT licensed (see LICENSE). Taken from the
plugin archive the user provided (`ponytail-pro.zip`): only
`skills/` (the 7 skills with their references), `commands/` (the 7
slash commands) and `LICENSE` were copied here. The plugin's
README, AGENTS.md, MIGRACION-v2.md and plugin manifests were not.

Skills: ponytail, ponytail-workflow, ponytail-audit,
ponytail-review, ponytail-debt, ponytail-gain, ponytail-help, plus
the gopencode self-knowledge skill (`skills/gopencode/`, written
for this repo — not from ponytail-pro): the map of gopencode's own
paths, config files and settings, including the rule that a
skill's frontmatter `name` must match its directory exactly; plus
the gopencode-wiki skill (`skills/gopencode-wiki/`, also written
for this repo): how to install a skill from a URL and how to
configure an MCP server.
Seed version 2 (the gopencode skill joined the set after v1).
Seed version 4 (the gopencode-wiki skill joined the set).
