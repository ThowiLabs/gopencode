# Seed skills (first-run install only)

This directory is the **install source** for the skills gopencode
ships — it is NOT the live skill set. The binary embeds it
(`//go:embed`, skills_seed.go) and, on the first run, copies the
skills that are not yet recorded as installed to
`~/.config/gopencode/skills` as normal files, plus the commands to
`~/.config/gopencode/commands`. From then on the installed copies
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
ponytail-review, ponytail-debt, ponytail-gain, ponytail-help.
