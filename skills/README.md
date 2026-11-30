# Skills

`zoidberg/` is a skill for coding assistants (Claude Code, Codex, Cursor and others that read the
[Agent Skills](https://agentskills.io/specification) format). Once it is in use, you describe the
procedure in plain words ("rotate the database password on staging and prod", "drain a node and
upgrade it"), or give a runbook or a script, and the assistant writes it as a zoidberg tool: real
checks on every step, secrets as references, a gate where a person decides, tests, `lint` and
documentation. It never runs the tool against a real system; its report ends with the exact commands
for you to run.

## Use it

Install the [`zoidberg` command](https://github.com/TheLoomLabs/zoidberg/blob/main/docs/install.md), then:

```sh
zoidberg skill install
```

It copies this skill to `~/.claude/skills/zoidberg` for Claude Code and `~/.agents/skills/zoidberg` for Codex,
for each of them you use, and they find it the next time they start. Run it again after you upgrade zoidberg.
`--project` puts it in the current folder (`.claude/skills` and `.agents/skills`) instead, for a team that
commits it; `--dry-run` shows what it would do. It never touches a `zoidberg` folder it did not make.

For another assistant that reads the [Agent Skills](https://agentskills.io/specification) format, or to do it
by hand, point the assistant at the skill from the folder of your tool, so that it matches the version of
zoidberg the tool uses:

```sh
go mod download
go list -m -f '{{.Dir}}' github.com/TheLoomLabs/zoidberg
```

The skill is in `skills/zoidberg` under the folder that prints. Most assistants take a folder of skills, or
let you copy or link the `zoidberg` folder into their skills folder. Linking keeps it the version of the module;
a copy keeps teaching the version it was taken from, which is why `zoidberg skill install` says which version
it copied.

The folder is in the module only for a zoidberg version that has the skill: if there is no `skills/`
under it, the tool is on an older zoidberg, and `go get github.com/TheLoomLabs/zoidberg@latest` brings
it up to date.

Then ask in plain words, with a tool in the folder or in an empty one. The assistant starts a tool with
`zoidberg init` when there is none, so it needs the `zoidberg` command installed.

## What is in it

- `zoidberg/SKILL.md`: the workflow, from reading the request to the report.
- `zoidberg/references/mistakes.md`: what `lint` finds and what it can't see.
- `zoidberg/references/shapes.md`: which step for which job, with code that compiles.

Its guides are the ones in [`docs/`](../docs/README.md); the skill links them from the module folder
above, so they always match the version. Tests hold the skill to the code: its links, its Go blocks, the
commands and flags it names, and the identifiers it uses.
