# AGENT_REGISTRY: grantz

The index of this project's `.claude/` directory, from the project kit
(`~/.claude/project-kit/`). Every rules file and subagent is linked here: a layer guide loads
by its `paths:`, and this file is how a session finds the rest. Keep only the rows that exist.

## Layer guides

None. grantz is a library whose package is the module root; the kit's layer templates
(api, panel, web, mobile) describe services and apps, and none fits. The global rules for Go
(`~/.claude/rules/go.md`, "A library module") and for schemas (`~/.claude/rules/database.md`)
cover the code here.

## Topic rules

None.

## Subagents

None.

## Global rules

The global rules (`~/.claude/CLAUDE.md`, `~/.claude/rules/`) apply on top of these files and
are never copied here. A project file adds to a global rule or is stricter; it never weakens
or replaces one (global CLAUDE.md §8).

## Maintenance

- Update this file when a rules file or subagent is added, removed, or changes status.
- Keep it under 200 lines.
- It says which files exist, never what the code does: an index locates, the code is the
  evidence.
